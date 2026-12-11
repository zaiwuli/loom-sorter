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

// TestReconcileForcePollAndErrorAttempts covers: a forced (manual) poll scans
// even under queue_only; auto_safe without the standing AllowAutoExecute
// opt-in stays a draft; repeated processing failures increment attempts.
func TestReconcileForcePollAndErrorAttempts(t *testing.T) {
	srv, h, mediaRoot, handoffDir := setupTestServer(t)

	writeLocalManifest := func(id, dir string) {
		outDir := filepath.Join(mediaRoot, "解压输出", "2026-01-03", dir)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := []byte("payload-" + dir)
		if err := os.WriteFile(filepath.Join(outDir, "2024-02-02 作品.zip"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		m := map[string]any{
			"schema":      "loom.handoff/v1",
			"manifest_id": id,
			"backend":     "local",
			"task_id":     "88",
			"source":      map[string]any{"name": dir + ".zip"},
			"output":      map[string]any{"ref": "media:/解压输出/2026-01-03/" + dir},
			"summary":     map[string]any{"file_count": 1, "total_bytes": len(content)},
			"status":      "ready",
		}
		b, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(handoffDir, id+".json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setMode := func(mode string) {
		rec := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{"on_notify_mode": mode})
		if rec.Code != http.StatusOK {
			t.Fatalf("set mode %s failed: %d", mode, rec.Code)
		}
	}

	// Force (manual) poll under queue_only scans and drafts.
	writeLocalManifest("01JTESTFORCE0000000000001", "pkgC")
	setMode("queue_only")
	results, err := srv.reconcileHandoffOnce(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "accepted" || results[0].PlanID == "" {
		t.Fatalf("expected forced poll to accept with plan, got %+v", results)
	}

	// auto_safe without AllowAutoExecute opt-in: draft only, never executes.
	writeLocalManifest("01JTESTFORCE0000000000002", "pkgD")
	setMode("auto_safe")
	results, err = srv.reconcileHandoffOnce(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "accepted" || results[0].PlanID == "" {
		t.Fatalf("expected auto_safe-without-opt-in to draft, got %+v", results)
	}
	plan, ok, _ := srv.store.GetPlan(results[0].PlanID, false)
	if !ok || plan.Status != "draft" {
		t.Fatalf("expected plan to stay draft without opt-in, got ok=%v status=%q", ok, plan.Status)
	}

	// Error attempts increment across forced retries (p115 backend absent).
	p115Manifest := map[string]any{
		"schema":      "loom.handoff/v1",
		"manifest_id": "01JTESTZZZERROR0000000001",
		"backend":     "p115",
		"task_id":     "99",
		"source":      map[string]any{"name": "pkgE.zip"},
		"output":      map[string]any{"ref": "p115:/cid/555", "cid": "555"},
		"summary":     map[string]any{"file_count": 0, "total_bytes": 0},
		"status":      "ready",
	}
	b, _ := json.Marshal(p115Manifest)
	if err := os.WriteFile(filepath.Join(handoffDir, "01JTESTZZZERROR0000000001.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.reconcileHandoffOnce(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	rec1, ok1 := srv.store.GetHandoffConsumed("01JTESTZZZERROR0000000001")
	if !ok1 || rec1.Status != "error" || rec1.Attempts != 1 {
		t.Fatalf("expected error attempt 1, got %+v ok=%v", rec1, ok1)
	}
	if _, err := srv.reconcileHandoffOnce(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	rec2, ok2 := srv.store.GetHandoffConsumed("01JTESTZZZERROR0000000001")
	if !ok2 || rec2.Status != "error" || rec2.Attempts != 2 {
		t.Fatalf("expected error attempt 2 after retry, got %+v ok=%v", rec2, ok2)
	}
}
