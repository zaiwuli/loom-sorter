package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestNotifyViaLoomForwardAndToggle(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true

	var mu sync.Mutex
	var gotSecret string
	var gotPayload loomNotifyPayload
	hits := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		gotSecret = r.Header.Get("X-Link-Secret")
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true,"accepted":true}`))
	}))
	defer mock.Close()

	// Pair via the real link-save endpoint.
	rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled":   true,
		"loom_url":  mock.URL,
		"secret":    "test-secret-123",
		"self_url":  "http://sorter.example:5657",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair save failed: %d %s", rec.Code, rec.Body.String())
	}

	srv.notifyViaLoomAsync(loomNotifyPayload{
		Event: "run_finished", Level: "done", Title: "整理完成",
		Fields: []loomNotifyField{{Label: "统计", Value: "完成 2"}},
		PlanID: "plan-1", RunID: "run-1",
	})

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := hits
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("notification was not forwarded to Loom")
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if gotSecret != "test-secret-123" {
		t.Fatalf("link secret header not sent, got %q", gotSecret)
	}
	if gotPayload.Title != "整理完成" || gotPayload.PlanID != "plan-1" || gotPayload.RunID != "run-1" || gotPayload.Source != "sorter" {
		t.Fatalf("unexpected forwarded payload: %+v", gotPayload)
	}
	mu.Unlock()

	// Toggle off: no further requests.
	rec = doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"app": map[string]any{"notify_via_loom": false},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle save failed: %d %s", rec.Code, rec.Body.String())
	}
	srv.notifyViaLoomAsync(loomNotifyPayload{Event: "x", Level: "done", Title: "不应发送"})
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	after := hits
	mu.Unlock()
	if after != 1 {
		t.Fatalf("disabled toggle must suppress forwarding, hits=%d", after)
	}
}

func TestNotifyRunFinishedLevels(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true

	var mu sync.Mutex
	var levels []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p loomNotifyPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		levels = append(levels, p.Level+":"+p.Title)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer mock.Close()

	rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": true, "loom_url": mock.URL, "secret": "test-secret-123",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair save failed: %d", rec.Code)
	}

	base := storage.RunRecord{ID: "run-1", PlanID: "plan-1", Backend: "p115"}
	done := base
	done.Status = "completed"
	done.Counters.Applied = 3
	srv.notifyRunFinished(done, storage.PlanRecord{ID: "plan-1"})

	partial := base
	partial.ID = "run-2"
	partial.Status = "partial"
	partial.Counters.Failed = 1
	srv.notifyRunFinished(partial, storage.PlanRecord{ID: "plan-1"})

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(levels)
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 2 forwarded notifications, got %d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(levels, ",")
	if !strings.Contains(joined, "done:整理完成") || !strings.Contains(joined, "warn:整理部分失败") {
		t.Fatalf("unexpected levels (async order may vary): %v", levels)
	}
}

// TestNotifyEarlyExecuteFailureAndPauseClassification covers silent-failure
// paths: a pre-run execution failure (plan not approved) still notifies, and
// pause reasons map to the right titles/levels. Redirects must not be followed.
func TestNotifyEarlyExecuteFailureAndPauseClassification(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true

	var mu sync.Mutex
	var titles []string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p loomNotifyPayload
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		titles = append(titles, p.Level+":"+p.Title)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer mock.Close()

	rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": true, "loom_url": mock.URL, "secret": "test-secret-123",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair save failed: %d", rec.Code)
	}

	// Draft plan -> Execute fails before any run exists; hook must still notify.
	plan := storage.PlanRecord{ID: "plan-early", Backend: "p115", LibraryRoot: "0", Status: "draft"}
	if _, err := srv.exec.Execute(context.Background(), plan, nil); err == nil {
		t.Fatal("expected PLAN_NOT_APPROVED error")
	}

	// Pause classification.
	srv.notifyRunPausedCircuit(storage.RunRecord{ID: "run-c", PlanID: "plan-early"}, "CANARY_FAILED")
	srv.notifyRunPausedCircuit(storage.RunRecord{ID: "run-s", PlanID: "plan-early"}, "STALE_PRECONDITION_THRESHOLD")

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(titles)
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 3 notifications, got %d (%v)", n, titles)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(titles, ",")
	for _, want := range []string{"failed:整理执行失败", "warn:整理已暂停（首波校验失败）", "warn:整理已暂停（状态漂移过多）"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing notification %q in %v", want, titles)
		}
	}
}

func TestNotifyViaLoomRefusesRedirect(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true

	var targetHits int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/landed", http.StatusFound)
	}))
	defer redirector.Close()

	rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": true, "loom_url": redirector.URL, "secret": "test-secret-123",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair save failed: %d %s", rec.Code, rec.Body.String())
	}
	srv.notifyViaLoomAsync(loomNotifyPayload{Event: "x", Level: "done", Title: "不应跟随重定向"})
	time.Sleep(600 * time.Millisecond)
	if n := atomic.LoadInt32(&targetHits); n != 0 {
		t.Fatalf("redirect was followed %d times (secret leak risk)", n)
	}
}

func TestNotifyViaLoomUnreachableDoesNotBlock(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": true, "loom_url": deadURL, "secret": "test-secret-123",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("pair save failed: %d %s", rec.Code, rec.Body.String())
	}
	start := time.Now()
	// Must return immediately (async) even though Loom is unreachable.
	srv.notifyViaLoomAsync(loomNotifyPayload{Event: "run_finished", Level: "done", Title: "整理完成"})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("notifyViaLoomAsync blocked for %v despite async design", elapsed)
	}
	srv.notifyRunFinished(storage.RunRecord{ID: "r1", PlanID: "p1", Status: "completed"}, storage.PlanRecord{ID: "p1"})
}
