package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func setupTestServer(t *testing.T) (*Server, http.Handler, string, string) {
	t.Helper()
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	mediaRoot := filepath.Join(tmp, "media")
	workDir := filepath.Join(tmp, "work")
	handoffDir := filepath.Join(workDir, ".loom-handoff")
	_ = os.MkdirAll(mediaRoot, 0o755)
	_ = os.MkdirAll(handoffDir, 0o755)

	st, err := storage.Open(dataDir, "test-secret-key-for-sorter-e2e")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cfg := config.Config{
		ListenAddr:         ":0",
		DataDir:            dataDir,
		MediaRoot:          mediaRoot,
		WorkDir:            workDir,
		HandoffDir:         handoffDir,
		P115HourlyLimit:    200,
		P115DailyLimit:     1200,
		TrashRetentionDays: 30,
		Version:            "1.0.0-test",
	}
	srv, err := NewServer(cfg, st, nil)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, srv.Handler(), mediaRoot, handoffDir
}

func doReq(t *testing.T, h http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if raw, ok := body.([]byte); ok {
			buf.Write(raw)
		} else {
			_ = json.NewEncoder(&buf).Encode(body)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEndToEndScanPreviewApproveExecuteRollbackAndPurge(t *testing.T) {
	_, h, mediaRoot, _ := setupTestServer(t)

	inbox := filepath.Join(mediaRoot, "inbox")
	libRoot := filepath.Join(mediaRoot, "library")
	_ = os.MkdirAll(inbox, 0o755)
	_ = os.MkdirAll(libRoot, 0o755)

	// Seed 1 video (> 100MB not needed if we adjust or use non-video/archive, or seed archive + ad + big-enough video?
	// Let's seed a 2024 archive, an ad .html, and a 2024-05-01 folder containing a gallery so none hit small-video rule!)
	galleryDir := filepath.Join(inbox, "2024-05-01 测试图集")
	_ = os.MkdirAll(galleryDir, 0o755)
	_ = os.WriteFile(filepath.Join(galleryDir, "01.jpg"), []byte("img1-data"), 0o644)
	_ = os.WriteFile(filepath.Join(galleryDir, "02.jpg"), []byte("img2-data"), 0o644)
	_ = os.WriteFile(filepath.Join(inbox, "新址防迷路.html"), []byte("spam"), 0o644)
	_ = os.WriteFile(filepath.Join(inbox, "pack.zip"), []byte("zipbytes"), 0o644)

	// 1. Scan
	rec := doReq(t, h, http.MethodPost, "/api/v1/scans", map[string]any{
		"backend":          "local",
		"root_ref":         inbox,
		"compute_local_sha1": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("scan failed (%d): %s", rec.Code, rec.Body.String())
	}
	var scanResp struct {
		Snapshot storage.Snapshot `json:"snapshot"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &scanResp)
	if scanResp.Snapshot.ID == "" || len(scanResp.Snapshot.Items) < 4 {
		t.Fatalf("unexpected snapshot: %+v", scanResp.Snapshot)
	}

	// 2. Preview twice -> verify deterministic content_hash (S-ARC-02)
	p1 := doReq(t, h, http.MethodPost, "/api/v1/plans/preview", map[string]any{
		"snapshot_id":  scanResp.Snapshot.ID,
		"library_root": libRoot,
	})
	p2 := doReq(t, h, http.MethodPost, "/api/v1/plans/preview", map[string]any{
		"snapshot_id":  scanResp.Snapshot.ID,
		"library_root": libRoot,
	})
	var plan1, plan2 struct {
		Plan storage.PlanRecord `json:"plan"`
	}
	_ = json.Unmarshal(p1.Body.Bytes(), &plan1)
	_ = json.Unmarshal(p2.Body.Bytes(), &plan2)
	if plan1.Plan.ContentHash == "" || plan1.Plan.ContentHash != plan2.Plan.ContentHash {
		t.Fatalf("content_hash not deterministic: %q vs %q", plan1.Plan.ContentHash, plan2.Plan.ContentHash)
	}
	if plan1.Plan.Stats.TrashCount != 1 {
		t.Fatalf("expected 1 trash op (ad .html), got %+v", plan1.Plan.Stats)
	}

	// 3. Verify S-SAF-01: executing unapproved plan is rejected
	exFail := doReq(t, h, http.MethodPost, "/api/v1/plans/"+plan1.Plan.ID+"/execute?sync=1", nil)
	if exFail.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 for unapproved execute, got %d", exFail.Code)
	}

	// 4. Verify S-SAF-03: wrong content_hash returns 409
	badHash := doReq(t, h, http.MethodPost, "/api/v1/plans/"+plan1.Plan.ID+"/approve", map[string]any{
		"content_hash":        "wronghash",
		"confirm_destructive": []string{"trash"},
	})
	if badHash.Code != http.StatusConflict {
		t.Fatalf("expected 409 for content_hash mismatch, got %d", badHash.Code)
	}

	// 5. Verify S-SAF-04: missing destructive confirmation returns 428
	noConf := doReq(t, h, http.MethodPost, "/api/v1/plans/"+plan1.Plan.ID+"/approve", map[string]any{
		"content_hash": plan1.Plan.ContentHash,
	})
	if noConf.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 when trash unconfirmed, got %d: %s", noConf.Code, noConf.Body.String())
	}

	// 6. Approve with correct hash + destructive confirm
	okApp := doReq(t, h, http.MethodPost, "/api/v1/plans/"+plan1.Plan.ID+"/approve", map[string]any{
		"content_hash":        plan1.Plan.ContentHash,
		"confirm_destructive": []string{"trash"},
	})
	if okApp.Code != http.StatusOK {
		t.Fatalf("approve failed (%d): %s", okApp.Code, okApp.Body.String())
	}

	// 7. Execute synchronously
	execRec := doReq(t, h, http.MethodPost, "/api/v1/plans/"+plan1.Plan.ID+"/execute?sync=1", nil)
	if execRec.Code != http.StatusOK {
		t.Fatalf("execute failed (%d): %s", execRec.Code, execRec.Body.String())
	}
	var execResp struct {
		Run storage.RunRecord `json:"run"`
	}
	_ = json.Unmarshal(execRec.Body.Bytes(), &execResp)
	if execResp.Run.Status != "completed" || execResp.Run.Counters.Applied < 3 {
		t.Fatalf("unexpected run outcome: %+v", execResp.Run)
	}

	// Verify pack.zip moved to library/压缩包/pack.zip and gallery moved to library/按日期/2024年/2024-05/2024-05-01 测试图集
	if _, err := os.Stat(filepath.Join(libRoot, "压缩包", "pack.zip")); err != nil {
		t.Fatalf("expected pack.zip in 压缩包: %v", err)
	}
	if _, err := os.Stat(filepath.Join(libRoot, ".sorter-trash", execResp.Run.ID, "新址防迷路.html")); err != nil {
		t.Fatalf("expected ad in .sorter-trash/<run_id>/: %v", err)
	}

	// 8. Build rollback plan, approve, and execute -> verify files restored to inbox!
	rbRec := doReq(t, h, http.MethodPost, "/api/v1/runs/"+execResp.Run.ID+"/rollback", map[string]any{})
	if rbRec.Code != http.StatusOK {
		t.Fatalf("rollback plan failed (%d): %s", rbRec.Code, rbRec.Body.String())
	}
	var rbPlan struct {
		Plan storage.PlanRecord `json:"plan"`
	}
	_ = json.Unmarshal(rbRec.Body.Bytes(), &rbPlan)
	if rbPlan.Plan.Kind != "rollback" || len(rbPlan.Plan.Operations) == 0 {
		t.Fatalf("invalid rollback plan: %+v", rbPlan.Plan)
	}
	appRB := doReq(t, h, http.MethodPost, "/api/v1/plans/"+rbPlan.Plan.ID+"/approve", map[string]any{
		"content_hash":        rbPlan.Plan.ContentHash,
		"confirm_destructive": []string{"rmdir_empty"},
	})
	if appRB.Code != http.StatusOK {
		t.Fatalf("approve rollback failed (%d): %s", appRB.Code, appRB.Body.String())
	}
	exRB := doReq(t, h, http.MethodPost, "/api/v1/plans/"+rbPlan.Plan.ID+"/execute?sync=1", nil)
	if exRB.Code != http.StatusOK {
		t.Fatalf("execute rollback failed (%d): %s", exRB.Code, exRB.Body.String())
	}
	if _, err := os.Stat(filepath.Join(inbox, "pack.zip")); err != nil {
		t.Fatalf("pack.zip was not restored to inbox after rollback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "新址防迷路.html")); err != nil {
		t.Fatalf("ad file was not restored from .sorter-trash after rollback: %v", err)
	}

	// 9. Purge plan phrase confirmation gate (S-SAF-04 / S-SAF-07)
	trashDir := filepath.Join(libRoot, ".sorter-trash", "RUN_PURGE_TEST")
	_ = os.MkdirAll(trashDir, 0o755)
	_ = os.WriteFile(filepath.Join(trashDir, "x.txt"), []byte("x"), 0o644)
	pgRec := doReq(t, h, http.MethodPost, "/api/v1/trash/purge-plan", map[string]any{
		"backend":      "local",
		"library_root": libRoot,
		"trash_run_id": "RUN_PURGE_TEST",
	})
	var pgPlan struct {
		Plan storage.PlanRecord `json:"plan"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &pgPlan)
	badPhrase := doReq(t, h, http.MethodPost, "/api/v1/plans/"+pgPlan.Plan.ID+"/approve", map[string]any{
		"content_hash": pgPlan.Plan.ContentHash,
	})
	if badPhrase.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 without purge phrase, got %d", badPhrase.Code)
	}
	goodPhrase := doReq(t, h, http.MethodPost, "/api/v1/plans/"+pgPlan.Plan.ID+"/approve", map[string]any{
		"content_hash":         pgPlan.Plan.ContentHash,
		"confirm_purge_phrase": "永久删除",
	})
	if goodPhrase.Code != http.StatusOK {
		t.Fatalf("purge approve failed (%d): %s", goodPhrase.Code, goodPhrase.Body.String())
	}
	exPG := doReq(t, h, http.MethodPost, "/api/v1/plans/"+pgPlan.Plan.ID+"/execute?sync=1", nil)
	if exPG.Code != http.StatusOK {
		t.Fatalf("purge execute failed: %s", exPG.Body.String())
	}
	if _, err := os.Stat(trashDir); !os.IsNotExist(err) {
		t.Fatalf("expected trash dir permanently deleted")
	}
}

func TestHandoffV1CompatibilityAndLegacyMigration(t *testing.T) {
	_, h, mediaRoot, handoffDir := setupTestServer(t)

	// Prepare extracted output matching Loom's loom.handoff/v1 manifest schema
	outDir := filepath.Join(mediaRoot, "解压输出", "2026-12-09", "pkgA")
	_ = os.MkdirAll(outDir, 0o755)
	content := []byte("sample-archive-output")
	_ = os.WriteFile(filepath.Join(outDir, "2024-08-01 作品.zip"), content, 0o644)

	validManifest := map[string]any{
		"schema":       "loom.handoff/v1",
		"manifest_id":  "01JTESTVALID00000000000001",
		"created_at":   "2026-12-09T07:30:00.000Z",
		"loom_version": "2.0.0",
		"task_id":      "42",
		"trigger":      "offline_chain",
		"backend":      "local",
		"source":       map[string]any{"name": "pkgA.zip", "volumes": 1, "total_bytes": 100, "route": "local_7zz"},
		"output":       map[string]any{"ref": "media:/解压输出/2026-12-09/pkgA", "cid": nil, "date_dir": "2026-12-09"},
		"summary":      map[string]any{"file_count": 1, "dir_count": 0, "total_bytes": len(content), "nested_archives": 0},
		"status":       "ready",
	}
	b1, _ := json.Marshal(validManifest)
	_ = os.WriteFile(filepath.Join(handoffDir, "01JTESTVALID00000000000001.json"), b1, 0o644)

	// Stale manifest with mismatched file_count (H-02)
	staleManifest := map[string]any{
		"schema":      "loom.handoff/v1",
		"manifest_id": "01JTESTSTALE00000000000002",
		"backend":     "local",
		"output":      map[string]any{"ref": "media:/解压输出/2026-12-09/pkgA"},
		"summary":     map[string]any{"file_count": 99, "total_bytes": 99999},
		"status":      "ready",
	}
	b2, _ := json.Marshal(staleManifest)
	_ = os.WriteFile(filepath.Join(handoffDir, "01JTESTSTALE00000000000002.json"), b2, 0o644)

	// Poll handoff
	pollRec := doReq(t, h, http.MethodPost, "/api/v1/handoff/poll", nil)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("handoff poll failed (%d): %s", pollRec.Code, pollRec.Body.String())
	}
	var pollResp struct {
		Consumed []storage.HandoffConsumed `json:"consumed"`
	}
	_ = json.Unmarshal(pollRec.Body.Bytes(), &pollResp)
	if len(pollResp.Consumed) != 2 {
		t.Fatalf("expected 2 manifests processed, got %+v", pollResp.Consumed)
	}
	byID := map[string]storage.HandoffConsumed{}
	for _, c := range pollResp.Consumed {
		byID[c.ManifestID] = c
	}
	if byID["01JTESTVALID00000000000001"].Status != "accepted" || byID["01JTESTVALID00000000000001"].PlanID == "" {
		t.Fatalf("expected valid manifest accepted with draft plan, got %+v", byID["01JTESTVALID00000000000001"])
	}
	if byID["01JTESTSTALE00000000000002"].Status != "stale" {
		t.Fatalf("expected stale manifest marked stale, got %+v", byID["01JTESTSTALE00000000000002"])
	}

	// Re-poll: accepted manifests are terminal (not reprocessed), but the
	// stale one is retryable and re-offered so a transient mismatch can heal.
	poll2 := doReq(t, h, http.MethodPost, "/api/v1/handoff/poll", nil)
	var pollResp2 struct {
		Count    int                    `json:"count"`
		Consumed []storage.HandoffConsumed `json:"consumed"`
	}
	_ = json.Unmarshal(poll2.Body.Bytes(), &pollResp2)
	if pollResp2.Count != 1 || len(pollResp2.Consumed) != 1 || pollResp2.Consumed[0].ManifestID != "01JTESTSTALE00000000000002" {
		t.Fatalf("expected only the stale manifest retried on second poll, got %+v", pollResp2.Consumed)
	}
	if pollResp2.Consumed[0].Status != "stale" {
		t.Fatalf("expected retried manifest to still be stale before the file fix, got %+v", pollResp2.Consumed[0])
	}

	// Fix the stale manifest's summary; the retry must now accept it (proving
	// stale no longer permanently loses the manifest).
	fixedManifest := map[string]any{
		"schema":      "loom.handoff/v1",
		"manifest_id": "01JTESTSTALE00000000000002",
		"backend":     "local",
		"task_id":     "43",
		"source":      map[string]any{"name": "pkgA.zip"},
		"output":      map[string]any{"ref": "media:/解压输出/2026-12-09/pkgA"},
		"summary":     map[string]any{"file_count": 1, "total_bytes": len(content)},
		"status":      "ready",
	}
	bf, _ := json.Marshal(fixedManifest)
	_ = os.WriteFile(filepath.Join(handoffDir, "01JTESTSTALE00000000000002.json"), bf, 0o644)
	poll3 := doReq(t, h, http.MethodPost, "/api/v1/handoff/poll", nil)
	var pollResp3 struct {
		Consumed []storage.HandoffConsumed `json:"consumed"`
	}
	_ = json.Unmarshal(poll3.Body.Bytes(), &pollResp3)
	if len(pollResp3.Consumed) != 1 || pollResp3.Consumed[0].Status != "accepted" {
		t.Fatalf("expected retried stale manifest to be accepted after fix, got %+v", pollResp3.Consumed)
	}
	// Task linkage projection now flows to the inbox UI contract.
	if pollResp3.Consumed[0].LoomTaskID != "43" || pollResp3.Consumed[0].Title != "pkgA.zip" {
		t.Fatalf("expected loom_task_id/title projection, got %+v", pollResp3.Consumed[0])
	}

	// Fully terminal now: a fourth poll processes nothing.
	poll4 := doReq(t, h, http.MethodPost, "/api/v1/handoff/poll", nil)
	var pollResp4 struct {
		Count int `json:"count"`
	}
	_ = json.Unmarshal(poll4.Body.Bytes(), &pollResp4)
	if pollResp4.Count != 0 {
		t.Fatalf("expected idempotent 0 after all manifests terminal, got %d", pollResp4.Count)
	}

	// Legacy migration import (H-09)
	legacyPayload := map[string]any{
		"schema":      "loom.legacy-export/v1",
		"exported_at": "2026-12-09T08:00:00Z",
		"data": map[string]any{
			"junk_sha1_blacklist": []string{strings.Repeat("b", 40)},
			"archiver_rules": map[string]any{
				"delete_before_year": 2019,
				"folder_year_overrides": []map[string]any{
					{"cid": "998877", "label": "2018归档", "year": 2018},
				},
			},
			"git_plan_config": map[string]any{"repo": "zaiwuli/plans", "branch": "main"},
		},
	}
	migRec := doReq(t, h, http.MethodPost, "/api/v1/migration/import", legacyPayload)
	if migRec.Code != http.StatusOK {
		t.Fatalf("legacy import failed (%d): %s", migRec.Code, migRec.Body.String())
	}
	if !strings.Contains(migRec.Body.String(), "ruleset_version") {
		t.Fatalf("expected new ruleset_version in migration response: %s", migRec.Body.String())
	}
}
