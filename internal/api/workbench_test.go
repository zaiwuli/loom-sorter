package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkbenchBrowsePoliciesLivePreviewAndExecute(t *testing.T) {
	_, h, mediaRoot, _ := setupTestServer(t)

	inbox := filepath.Join(mediaRoot, "unpack")
	libRoot := filepath.Join(mediaRoot, "library")
	packDir := filepath.Join(inbox, "2025-01-10 混合目录")
	_ = os.MkdirAll(packDir, 0o755)
	_ = os.MkdirAll(libRoot, 0o755)
	_ = os.WriteFile(filepath.Join(packDir, "clip1.mp4"), []byte("v1"), 0o644)
	_ = os.WriteFile(filepath.Join(packDir, "archive.zip"), []byte("zipdata"), 0o644)
	_ = os.WriteFile(filepath.Join(inbox, "standalone.zip"), []byte("z2"), 0o644)

	// 1. Browse directory
	rec := doReq(t, h, http.MethodGet, "/api/v1/browse?backend=local&ref="+url.QueryEscape(inbox), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("browse failed (%d): %s", rec.Code, rec.Body.String())
	}
	var browseResp struct {
		CurrentRef  string             `json:"current_ref"`
		Breadcrumbs []BrowseBreadcrumb `json:"breadcrumbs"`
		Entries     []BrowseEntry      `json:"entries"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &browseResp)
	if len(browseResp.Entries) != 2 || len(browseResp.Breadcrumbs) < 2 {
		t.Fatalf("unexpected browse resp: %+v", browseResp)
	}
	var dirEntry BrowseEntry
	for _, e := range browseResp.Entries {
		if e.Kind == "dir" {
			dirEntry = e
		}
	}
	if dirEntry.StableKey == "" {
		t.Fatalf("missing dir entry in browse")
	}

	// 2. Live preview in memory (zero DB snapshot persistence)
	prev1 := doReq(t, h, http.MethodPost, "/api/v1/workbench/preview", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
	})
	if prev1.Code != http.StatusOK {
		t.Fatalf("preview1 failed (%d): %s", prev1.Code, prev1.Body.String())
	}
	var pResp1 struct {
		Cached     bool             `json:"cached"`
		TargetTree []TargetTreeNode `json:"target_tree"`
		Plan       struct {
			ContentHash string `json:"content_hash"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(prev1.Body.Bytes(), &pResp1)
	if pResp1.Cached || len(pResp1.TargetTree) == 0 {
		t.Fatalf("unexpected preview1: %+v", pResp1)
	}

	// 3. Persist KEEP_WHOLE policy on packDir -> re-preview hits cache & reflects KEEP_WHOLE
	polRec := doReq(t, h, http.MethodPut, "/api/v1/folder-policies", map[string]any{
		"backend":    "local",
		"folder_key": dirEntry.StableKey,
		"name":       dirEntry.Name,
		"rel_path":   dirEntry.RelPath,
		"policy":     "KEEP_WHOLE",
	})
	if polRec.Code != http.StatusOK {
		t.Fatalf("upsert policy failed (%d): %s", polRec.Code, polRec.Body.String())
	}
	prev2 := doReq(t, h, http.MethodPost, "/api/v1/workbench/preview", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
	})
	var pResp2 struct {
		Cached     bool             `json:"cached"`
		TargetTree []TargetTreeNode `json:"target_tree"`
		Plan       struct {
			ContentHash string `json:"content_hash"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(prev2.Body.Bytes(), &pResp2)
	if !pResp2.Cached {
		t.Fatalf("expected second live preview to hit in-memory snapshot cache")
	}
	foundKeepWhole := false
	for _, node := range pResp2.TargetTree {
		for _, it := range node.Items {
			if it.FolderPolicy == "KEEP_WHOLE" && it.Kind == "dir" {
				foundKeepWhole = true
			}
		}
	}
	if !foundKeepWhole {
		t.Fatalf("expected KEEP_WHOLE dir unit in target_tree, got %+v", pResp2.TargetTree)
	}

	// 4. Switch policy to STAGING -> dir is skipped under [暂存 STAGING]
	_ = doReq(t, h, http.MethodPut, "/api/v1/folder-policies", map[string]any{
		"backend":    "local",
		"folder_key": dirEntry.StableKey,
		"policy":     "STAGING",
	})
	prev3 := doReq(t, h, http.MethodPost, "/api/v1/workbench/preview", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
	})
	var pResp3 struct {
		TargetTree []TargetTreeNode `json:"target_tree"`
		Plan       struct {
			ContentHash string `json:"content_hash"`
		} `json:"plan"`
	}
	_ = json.Unmarshal(prev3.Body.Bytes(), &pResp3)
	foundStaging := false
	for _, node := range pResp3.TargetTree {
		if node.TargetDir == "[暂存 STAGING]" && node.Count == 1 {
			foundStaging = true
		}
	}
	if !foundStaging {
		t.Fatalf("expected [暂存 STAGING] bucket, got %+v", pResp3.TargetTree)
	}

	// 5. Execute in-place from Workbench
	execRec := doReq(t, h, http.MethodPost, "/api/v1/workbench/execute?sync=1", map[string]any{
		"backend":      "local",
		"root_ref":     inbox,
		"library_root": libRoot,
		"content_hash": pResp3.Plan.ContentHash,
	})
	if execRec.Code != http.StatusOK {
		t.Fatalf("workbench execute failed (%d): %s", execRec.Code, execRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(libRoot, "压缩包", "standalone.zip")); err != nil {
		t.Fatalf("expected standalone.zip moved to library: %v", err)
	}
	if _, err := os.Stat(packDir); err != nil {
		t.Fatalf("expected STAGING dir kept in place: %v", err)
	}

	// 6. Visual Rules render roundtrip
	curRules := doReq(t, h, http.MethodGet, "/api/v1/rules", nil)
	var rulesResp map[string]any
	_ = json.Unmarshal(curRules.Body.Bytes(), &rulesResp)
	renderRec := doReq(t, h, http.MethodPost, "/api/v1/rules/render", map[string]any{
		"ruleset": rulesResp["ruleset"],
	})
	if renderRec.Code != http.StatusOK {
		t.Fatalf("rules render failed (%d): %s", renderRec.Code, renderRec.Body.String())
	}
}
