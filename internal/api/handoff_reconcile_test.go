package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestReconcileQueueOnlyThenAutoPreview verifies the unified OnNotifyMode
// policy in the single handoff reconcile path: background (non-force)
// reconcile under queue_only records the manifest as queued without scanning
// or creating plans, and switching to auto_preview later processes it.
func TestReconcileQueueOnlyThenAutoPreview(t *testing.T) {
	srv, h, mediaRoot, handoffDir := setupTestServer(t)

	outDir := filepath.Join(mediaRoot, "解压输出", "2026-01-02", "pkgB")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("queue-only-payload")
	if err := os.WriteFile(filepath.Join(outDir, "2024-01-01 作品.zip"), content, 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"schema":     "loom.handoff/v1",
		"manifest_id": "01JTESTQUEUED0000000000001",
		"backend":    "local",
		"task_id":    "77",
		"source":     map[string]any{"name": "pkgB.zip"},
		"output":     map[string]any{"ref": "media:/解压输出/2026-01-02/pkgB"},
		"summary":    map[string]any{"file_count": 1, "total_bytes": len(content)},
		"status":     "ready",
	}
	b, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(handoffDir, "01JTESTQUEUED0000000000001.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	setMode := func(mode string) {
		rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{"on_notify_mode": mode})
		if rec.Code != http.StatusOK {
			t.Fatalf("set mode %s failed: %d %s", mode, rec.Code, rec.Body.String())
		}
	}

	setMode("queue_only")
	results, err := srv.reconcileHandoffOnce(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "queued" {
		t.Fatalf("expected 1 queued result, got %+v", results)
	}
	if plans, _ := srv.store.ListPlans(10); len(plans) != 0 {
		t.Fatalf("queue_only must not create plans, got %d", len(plans))
	}

	// Still queued: a second background pass is a no-op (no duplicate work).
	results, err = srv.reconcileHandoffOnce(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("expected queued manifest skipped while queue_only, got %+v", results)
	}

	// Switching policy to auto_preview processes the queued manifest.
	setMode("auto_preview")
	results, err = srv.reconcileHandoffOnce(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "accepted" || results[0].PlanID == "" {
		t.Fatalf("expected queued manifest accepted with plan after auto_preview, got %+v", results)
	}
	if plans, _ := srv.store.ListPlans(10); len(plans) == 0 {
		t.Fatalf("expected a draft plan after auto_preview reconcile")
	}
}
