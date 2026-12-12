package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestCD2ActiveLockedRefsIncludesExtractOfflineRoots(t *testing.T) {
	srv, _, _, _ := setupTestServer(t)
	srv.allowLoopbackLinks = true

	loomTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                 true,
			"active_locked_cids": []string{"200", "300"},
		})
	}))
	defer loomTS.Close()

	// Seed link metadata (CIDs 200 & 300 are intentionally NOT in cd2_cid_path_cache).
	if err := srv.store.SetJSON("loom_link_config", LoomLinkConfig{
		Enabled:           true,
		LoomURL:           loomTS.URL,
		CloudRootCID:      "100",
		CloudRootName:     "云锦目录",
		ExtractOutputCID:  "200",
		ExtractOutputName: "解压输出",
		OfflineCID:        "300",
		OfflineName:       "离线下载",
	}); err != nil {
		t.Fatalf("save link config: %v", err)
	}

	// Case 1: explicit LoomExtractPath / LoomOfflinePath configured on CD2.
	if err := srv.store.SetJSON("cd2_settings", CD2Settings{
		Enabled:         true,
		RootPath:        "/115",
		P115MountPrefix: "/115",
		LoomExtractPath: "/115/custom_extract",
		LoomOfflinePath: "/115/custom_offline",
	}); err != nil {
		t.Fatalf("save cd2 settings: %v", err)
	}
	locked := srv.activeLockedRefs(context.Background(), "cd2")
	if !locked["/115/custom_extract"] || !locked["/115/custom_offline"] {
		t.Fatalf("expected explicit CD2 extract/offline roots locked, got %+v", locked)
	}

	// Case 2: explicit paths empty -> falls back to guessed Loom subdirs.
	if err := srv.store.SetJSON("cd2_settings", CD2Settings{
		Enabled:         true,
		RootPath:        "/115",
		P115MountPrefix: "/115",
	}); err != nil {
		t.Fatalf("save cd2 settings: %v", err)
	}
	locked = srv.activeLockedRefs(context.Background(), "cd2")
	if !locked["/115/云锦目录/解压输出"] || !locked["/115/云锦目录/离线下载"] {
		t.Fatalf("expected guessed CD2 extract/offline roots locked, got %+v", locked)
	}
}

func TestLoomTaskMarkedSortedOnlyAfterSuccessfulExecute(t *testing.T) {
	srv, h, mediaRoot, _ := setupTestServer(t)

	inbox := filepath.Join(mediaRoot, "inbox_sort")
	libRoot := filepath.Join(mediaRoot, "lib_sort")
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(libRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(inbox, "movie_a.mp4")
	if err := os.WriteFile(fileA, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Preview via workbench to populate cache and get content_hash.
	prev := doReq(t, h, http.MethodPost, "/api/v1/workbench/preview", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
	})
	if prev.Code != http.StatusOK {
		t.Fatalf("workbench preview failed: %d %s", prev.Code, prev.Body.String())
	}
	var prevResp struct {
		Plan struct {
			ContentHash string `json:"content_hash"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(prev.Body.Bytes(), &prevResp)

	// Remove source file before execute so the run fails/skips or fails precondition.
	// To guarantee a failed counter, create a conflicting non-empty file at destination
	// or make the source unreadable — easiest: delete source after preview so executor fails/aborts.
	// First test /api/v1/plans/{id}/execute with a plan whose operation fails.
	snapRec := doReq(t, h, http.MethodPost, "/api/v1/scans", map[string]any{
		"backend":  "local",
		"root_ref": inbox,
	})
	if snapRec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", snapRec.Code, snapRec.Body.String())
	}
	var scanResp struct {
		Snapshot storage.Snapshot `json:"snapshot"`
	}
	_ = json.Unmarshal(snapRec.Body.Bytes(), &scanResp)

	planPrev := doReq(t, h, http.MethodPost, "/api/v1/plans/preview", map[string]any{
		"snapshot_id":  scanResp.Snapshot.ID,
		"library_root": libRoot,
	})
	if planPrev.Code != http.StatusOK {
		t.Fatalf("plans preview failed: %d %s", planPrev.Code, planPrev.Body.String())
	}
	var planResp struct {
		Plan storage.PlanRecord `json:"plan"`
	}
	_ = json.Unmarshal(planPrev.Body.Bytes(), &planResp)

	// Block the destination root with a regular file so the move deterministically
	// fails on every platform. os.Chmod is a no-op for permission checks on Windows,
	// which made this test pass/fail depending on the OS.
	blockedRoot := libRoot + "-blocked-dir"
	if err := os.Rename(libRoot, blockedRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libRoot, []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	restored := false
	restoreRoot := func() {
		if restored {
			return
		}
		restored = true
		_ = os.Remove(libRoot)
		_ = os.Rename(blockedRoot, libRoot)
	}
	t.Cleanup(restoreRoot)

	doReqTimeout := func(target string, payload any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	execFail := doReqTimeout("/api/v1/plans/"+planResp.Plan.ID+"/run?sync=1", map[string]any{
		"content_hash":        planResp.Plan.ContentHash,
		"confirm_destructive": []string{"trash"},
		"loom_task_id":        701,
	})
	if execFail.Code != http.StatusOK && execFail.Code != http.StatusConflict {
		t.Fatalf("unexpected status on failing plan run: %d %s", execFail.Code, execFail.Body.String())
	}
	states := srv.loadLoomTaskStates()
	if st, ok := states["701"]; ok && st.SortStatus == "sorted" {
		t.Fatalf("task 701 must NOT be marked sorted when plan execution failed, got %+v", st)
	}

	// Same failure check via /api/v1/workbench/execute?sync=1.
	wbFail := doReqTimeout("/api/v1/workbench/execute?sync=1", map[string]any{
		"backend":             "local",
		"root_ref":            inbox,
		"library_root":        libRoot,
		"content_hash":        prevResp.Plan.ContentHash,
		"confirm_destructive": []string{"trash"},
		"loom_task_id":        702,
	})
	if wbFail.Code != http.StatusOK && wbFail.Code != http.StatusConflict {
		t.Fatalf("unexpected status on failing workbench execute: %d %s", wbFail.Code, wbFail.Body.String())
	}
	states = srv.loadLoomTaskStates()
	if st, ok := states["702"]; ok && st.SortStatus == "sorted" {
		t.Fatalf("task 702 must NOT be marked sorted when workbench execution failed, got %+v", st)
	}

	// Restore a usable libRoot and run workbench execute -> should succeed and mark task 703 sorted.
	restoreRoot()
	prevOK := doReq(t, h, http.MethodPost, "/api/v1/workbench/preview", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
	})
	var prevOKResp struct {
		Plan struct {
			ContentHash string `json:"content_hash"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(prevOK.Body.Bytes(), &prevOKResp)

	wbOK := doReq(t, h, http.MethodPost, "/api/v1/workbench/execute?sync=1", map[string]any{
		"backend":             "local",
		"root_ref":            inbox,
		"library_root":        libRoot,
		"content_hash":        prevOKResp.Plan.ContentHash,
		"confirm_destructive": []string{"trash"},
		"loom_task_id":        703,
	})
	if wbOK.Code != http.StatusOK {
		t.Fatalf("workbench execute should succeed: %d %s", wbOK.Code, wbOK.Body.String())
	}
	states = srv.loadLoomTaskStates()
	if st := states["703"]; st.SortStatus != "sorted" || st.LastPlanID == "" {
		t.Fatalf("task 703 should be marked sorted after successful execution, got %+v", st)
	}
}

func TestEffectiveLibraryRootCD2InheritsLoomCloudRootName(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)

	if err := srv.store.SetJSON("loom_link_config", LoomLinkConfig{
		Enabled:       true,
		LoomURL:       "http://loom.local:8080",
		CloudRootCID:  "100",
		CloudRootName: "云锦目录",
	}); err != nil {
		t.Fatal(err)
	}

	// Default (cd2.library_root unset) should inherit Loom's CloudRootName.
	root, src := srv.effectiveLibraryRoot("cd2")
	if root != "/115/云锦目录" || src != "来自云锦" {
		t.Fatalf("expected /115/云锦目录 (来自云锦), got %q (%q)", root, src)
	}

	// Partial CD2 settings update without library_root must NOT freeze library_root to RootPath.
	rec := doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"cd2": map[string]any{
			"enabled":   true,
			"address":   "http://cd2:19798",
			"root_path": "/115open",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("partial cd2 save failed: %d %s", rec.Code, rec.Body.String())
	}
	root, src = srv.effectiveLibraryRoot("cd2")
	if root != "/115open/云锦目录" || src != "来自云锦" {
		t.Fatalf("expected /115open/云锦目录 (来自云锦) after partial save, got %q (%q)", root, src)
	}

	// Explicit cd2.library_root takes precedence over CloudRootName.
	rec = doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"cd2": map[string]any{
			"library_root": "/115open/我的库",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("explicit library_root save failed: %d %s", rec.Code, rec.Body.String())
	}
	root, src = srv.effectiveLibraryRoot("cd2")
	if root != "/115open/我的库" || src != "本机设置" {
		t.Fatalf("expected /115open/我的库 (本机设置), got %q (%q)", root, src)
	}

	// Clearing both cd2.library_root and CloudRootName falls back to cd2.RootPath.
	_ = doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"cd2": map[string]any{"library_root": ""},
	})
	_ = srv.store.SetJSON("loom_link_config", LoomLinkConfig{Enabled: false})
	root, src = srv.effectiveLibraryRoot("cd2")
	if root != "/115open" || src != "CD2 根目录" {
		t.Fatalf("expected /115open (CD2 根目录), got %q (%q)", root, src)
	}
}

func TestPartialPutLinkPreservesLoomURL(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)

	seed := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled":  true,
		"loom_url": "http://loom.local:8080/",
	})
	if seed.Code != http.StatusOK {
		t.Fatalf("seed link failed: %d %s", seed.Code, seed.Body.String())
	}

	// Toggle enabled=false without loom_url must preserve loom_url.
	off := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": false,
	})
	if off.Code != http.StatusOK {
		t.Fatalf("disable link failed: %d %s", off.Code, off.Body.String())
	}
	cfg := srv.loadLoomLinkConfig()
	if cfg.Enabled || cfg.LoomURL != "http://loom.local:8080" {
		t.Fatalf("expected enabled=false and preserved loom_url, got %+v", cfg)
	}

	// Toggle enabled=true without loom_url must also preserve loom_url.
	on := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"enabled": true,
	})
	if on.Code != http.StatusOK {
		t.Fatalf("enable link failed: %d %s", on.Code, on.Body.String())
	}
	cfg = srv.loadLoomLinkConfig()
	if !cfg.Enabled || cfg.LoomURL != "http://loom.local:8080" {
		t.Fatalf("expected enabled=true and preserved loom_url, got %+v", cfg)
	}

	// Explicit empty loom_url clears it.
	clr := doReq(t, h, http.MethodPut, "/api/v1/link", map[string]any{
		"loom_url": "",
	})
	if clr.Code != http.StatusOK {
		t.Fatalf("clear loom_url failed: %d %s", clr.Code, clr.Body.String())
	}
	cfg = srv.loadLoomLinkConfig()
	if cfg.LoomURL != "" {
		t.Fatalf("expected explicit empty loom_url to clear, got %q", cfg.LoomURL)
	}
}

func TestPlanOverrideAppliesPinAndCollection(t *testing.T) {
	_, h, mediaRoot, _ := setupTestServer(t)

	inbox := filepath.Join(mediaRoot, "override_inbox")
	libRoot := filepath.Join(mediaRoot, "override_lib")
	subDir := filepath.Join(inbox, "SeriesPack")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(libRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "ep01.mp4"), []byte("e1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "ep02.mp4"), []byte("e2"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanRec := doReq(t, h, http.MethodPost, "/api/v1/scans", map[string]any{
		"backend":  "local",
		"root_ref": inbox,
	})
	if scanRec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", scanRec.Code, scanRec.Body.String())
	}
	var scanResp struct {
		Snapshot storage.Snapshot `json:"snapshot"`
	}
	_ = json.Unmarshal(scanRec.Body.Bytes(), &scanResp)

	prevRec := doReq(t, h, http.MethodPost, "/api/v1/plans/preview", map[string]any{
		"snapshot_id":  scanResp.Snapshot.ID,
		"library_root": libRoot,
	})
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	var prevResp struct {
		Plan      storage.PlanRecord  `json:"plan"`
		Decisions []planner.DecisionDetail `json:"decisions"`
	}
	_ = json.Unmarshal(prevRec.Body.Bytes(), &prevResp)

	var fileKey, dirKey string
	for _, d := range prevResp.Decisions {
		if d.Facts.Kind == "file" && fileKey == "" {
			fileKey = d.Facts.StableKey
		}
		if d.Facts.Kind == "dir" && dirKey == "" {
			dirKey = d.Facts.StableKey
		}
	}
	if fileKey == "" {
		t.Fatalf("expected at least one file decision, got %+v", prevResp.Decisions)
	}

	// Override pin=true -> file decision must become skip with USER_PINNED reason.
	pinRec := doReq(t, h, http.MethodPost, "/api/v1/plans/"+prevResp.Plan.ID+"/override", map[string]any{
		"stable_key": fileKey,
		"field":      "pin",
		"value":      "true",
	})
	if pinRec.Code != http.StatusOK {
		t.Fatalf("pin override failed: %d %s", pinRec.Code, pinRec.Body.String())
	}
	var pinResp struct {
		Plan      storage.PlanRecord  `json:"plan"`
		Decisions []planner.DecisionDetail `json:"decisions"`
	}
	_ = json.Unmarshal(pinRec.Body.Bytes(), &pinResp)
	foundPinned := false
	for _, d := range pinResp.Decisions {
		if d.Facts.StableKey == fileKey && d.Facts.Pinned && d.Decision.Action == "skip" {
			foundPinned = true
		}
	}
	if !foundPinned {
		t.Fatalf("expected pinned key %q to become skip in override response, got %+v", fileKey, pinResp.Decisions)
	}

	// Override collection=true on dir -> analyzer must receive CollectionKeys.
	if dirKey != "" {
		collRec := doReq(t, h, http.MethodPost, "/api/v1/plans/"+pinResp.Plan.ID+"/override", map[string]any{
			"stable_key": dirKey,
			"field":      "collection",
			"value":      "true",
		})
		if collRec.Code != http.StatusOK {
			t.Fatalf("collection override failed: %d %s", collRec.Code, collRec.Body.String())
		}
		var collResp struct {
			Decisions []planner.DecisionDetail `json:"decisions"`
		}
		_ = json.Unmarshal(collRec.Body.Bytes(), &collResp)
		foundColl := false
		for _, d := range collResp.Decisions {
			if d.Facts.StableKey == dirKey && d.Facts.IsCollection {
				foundColl = true
			}
		}
		if !foundColl {
			t.Fatalf("expected collection key %q to have IsCollection=true, got %+v", dirKey, collResp.Decisions)
		}
	}
}
