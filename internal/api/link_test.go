package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestLoomBidirectionalLinkPairNotifyAndTasks(t *testing.T) {
	tmp := t.TempDir()
	store, err := storage.Open(tmp, "")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	cfg := config.Config{
		Version:            "test-v1",
		DataDir:            tmp,
		MediaRoot:          tmp,
		WorkDir:            tmp,
		HandoffDir:         path.Join(tmp, ".handoff"),
		P115HourlyLimit:    200,
		P115DailyLimit:     1200,
		TrashRetentionDays: 30,
	}
	srv, err := NewServer(cfg, store, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.allowLoopbackLinks = true
	defer srv.Close()
	sorterTS := httptest.NewServer(srv.Handler())
	defer sorterTS.Close()

	// Spin up a mock Loom server that speaks the exact /api/v1/link/* contract.
	var receivedSecret string
	var receivedSorterURL string
	loomMux := http.NewServeMux()
	loomMux.HandleFunc("POST /api/v1/link/handshake", func(w http.ResponseWriter, r *http.Request) {
		receivedSecret = r.Header.Get("X-Link-Secret")
		var body struct {
			SorterURL string `json:"sorter_url"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		receivedSorterURL = body.SorterURL
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"service":             "loom",
			"version":             "2.0.0",
			"cloud_root_cid":      "100",
			"cloud_root_name":     "云锦目录",
			"extract_output_cid":  "200",
			"extract_output_name": "解压输出",
			"offline_cid":         "300",
			"offline_name":        "离线下载",
		})
	})
	loomMux.HandleFunc("GET /api/v1/link/tasks", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Link-Secret") != "pair-secret-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                  true,
			"cloud_root_cid":      "100",
			"cloud_root_name":     "云锦目录",
			"extract_output_cid":  "200",
			"extract_output_name": "解压输出",
			"active_locked_cids":  []string{"201"},
			"items": []map[string]any{
				{
					"id":               101,
					"kind":             "extract",
					"title":            "Movie.2026.zip",
					"status":           "done",
					"stage":            "done",
					"target_cid":       "200",
					"resolved_backend": "p115",
					"resolved_ref":     "200",
					"resolved_label":   "解压输出",
				},
			},
		})
	})
	loomTS := httptest.NewServer(loomMux)
	defer loomTS.Close()

	// 1. Pair Sorter -> Loom
	pairBody, _ := json.Marshal(map[string]any{
		"loom_url":       loomTS.URL,
		"self_url":       sorterTS.URL,
		"secret":         "pair-secret-123",
		"on_notify_mode": "queue_only",
	})
	resp, err := http.Post(sorterTS.URL+"/api/v1/link/pair", "application/json", bytes.NewReader(pairBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("pair failed: err=%v resp=%v", err, resp)
	}
	var pairRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&pairRes)
	resp.Body.Close()
	if pairRes["ok"] != true {
		t.Fatalf("expected pair ok=true, got %+v", pairRes)
	}
	if receivedSecret != "pair-secret-123" || receivedSorterURL != sorterTS.URL {
		t.Fatalf("unexpected handshake values: secret=%q sorterURL=%q", receivedSecret, receivedSorterURL)
	}

	// 2. Verify pulled task shows up in /api/v1/loom-tasks even without loom.db
	resp, err = http.Get(sorterTS.URL + "/api/v1/loom-tasks")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("loom-tasks failed: err=%v", err)
	}
	var tasksRes struct {
		Available bool `json:"available"`
		Items     []struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"items"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tasksRes)
	resp.Body.Close()
	if !tasksRes.Available || len(tasksRes.Items) != 1 || tasksRes.Items[0].ID != 101 {
		t.Fatalf("expected pulled task #101 with available=true, got %+v", tasksRes)
	}

	// 3. Notify with wrong secret should return 401
	notifyBody := `{"event":"task_done","task_id":202,"kind":"extract","title":"Anime.EP01.rar","target_cid":"200","output_name":"解压输出"}`
	req, _ := http.NewRequest(http.MethodPost, sorterTS.URL+"/api/v1/link/notify", bytes.NewBufferString(notifyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Link-Secret", "wrong-secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong secret, got err=%v status=%v", err, resp.StatusCode)
	}
	resp.Body.Close()

	// 4. Notify with correct secret under default queue_only mode adds task with 0 plans generated
	req, _ = http.NewRequest(http.MethodPost, sorterTS.URL+"/api/v1/link/notify", bytes.NewBufferString(notifyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Link-Secret", "pair-secret-123")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("notify failed: err=%v status=%v", err, resp.StatusCode)
	}
	var notifyRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&notifyRes)
	resp.Body.Close()
	if notifyRes["on_notify_mode"] != "queue_only" {
		t.Fatalf("expected queue_only, got %+v", notifyRes)
	}

	resp, _ = http.Get(sorterTS.URL + "/api/v1/loom-tasks")
	tasksRes.Items = nil
	_ = json.NewDecoder(resp.Body).Decode(&tasksRes)
	resp.Body.Close()
	if len(tasksRes.Items) != 2 || tasksRes.Items[0].ID != 202 {
		t.Fatalf("expected newly notified task #202 at top, got %+v", tasksRes.Items)
	}
	plans, _ := store.ListPlans(10)
	if len(plans) != 0 {
		t.Fatalf("expected 0 auto-generated plans in queue_only mode, got %d", len(plans))
	}
}
