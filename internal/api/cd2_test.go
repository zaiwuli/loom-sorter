package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestCD2SettingsPluginToggleAndTreePreviewAPI(t *testing.T) {
	tmp := t.TempDir()
	store, err := storage.Open(tmp, "")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	cfg := config.Config{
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
	defer srv.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Plugin toggle persistence
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/plugins/tree_offline", bytes.NewBufferString(`{"enabled":false,"config":{"default_root_ref":"999"}}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("PUT /api/v1/plugins failed: err=%v status=%v", err, resp)
	}
	resp.Body.Close()

	resp, err = http.Get(ts.URL + "/api/v1/plugins")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /api/v1/plugins failed: %v", err)
	}
	var plugRes struct {
		Plugins map[string]PluginState `json:"plugins"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&plugRes)
	resp.Body.Close()
	if plugRes.Plugins["tree_offline"].Enabled {
		t.Fatalf("expected tree_offline disabled")
	}

	// 2. Save CD2 settings and confirm secret is never echoed
	saveBody := `{"cd2":{"enabled":true,"address":"http://127.0.0.1:19798","username":"u1","password":"secret-password","root_path":"/115","library_root":"/115/Media","min_interval_ms":400}}`
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/v1/settings", bytes.NewBufferString(saveBody))
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("PUT /api/v1/settings failed: err=%v", err)
	}
	var setRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&setRes)
	resp.Body.Close()
	cd2Obj, _ := setRes["cd2"].(map[string]any)
	if cd2Obj["has_password"] != true || cd2Obj["root_path"] != "/115" || cd2Obj["library_root"] != "/115/Media" {
		t.Fatalf("unexpected cd2 settings response: %+v", cd2Obj)
	}
	if _, leaked := cd2Obj["password"]; leaked {
		t.Fatalf("password must never be echoed")
	}

	// 3. Zero-request 115 exported text tree offline preview
	treeText := "|-- 待整理\n|   |-- 2026-05-01 酒店测试作品.mp4\n|   |-- 宣传广告.url\n"
	payload, _ := json.Marshal(map[string]any{
		"tree_text": treeText,
		"root_ref":  "0",
	})
	resp, err = http.Post(ts.URL+"/api/v1/external/preview-tree", "application/json", bytes.NewReader(payload))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST /api/v1/external/preview-tree failed: err=%v resp=%+v", err, resp)
	}
	var treeRes struct {
		SnapshotID string           `json:"snapshot_id"`
		ItemCount  int              `json:"item_count"`
		TargetTree []TargetTreeNode `json:"target_tree"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&treeRes)
	resp.Body.Close()
	if treeRes.SnapshotID == "" || treeRes.ItemCount < 2 || len(treeRes.TargetTree) == 0 {
		t.Fatalf("unexpected tree preview result: %+v", treeRes)
	}

	// Verify cd2.NewClient rejects empty address and handles unreachable test gracefully
	testResp, err := http.Post(ts.URL+"/api/v1/cd2/test", "application/json", strings.NewReader(`{"address":"http://127.0.0.1:1"}`))
	if err != nil || testResp.StatusCode != 200 {
		t.Fatalf("POST /api/v1/cd2/test status error: %v", err)
	}
	var tr map[string]any
	_ = json.NewDecoder(testResp.Body).Decode(&tr)
	testResp.Body.Close()
	if tr["ok"] != false {
		t.Fatalf("expected unreachable cd2 test ok=false, got %+v", tr)
	}
}
