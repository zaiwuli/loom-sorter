package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/loombridge"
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

type fakeCD2Lister struct {
	dirs map[string][]adapter.Entry
}

func (f *fakeCD2Lister) ListDir(_ context.Context, dirRef storage.BackendRef) ([]adapter.Entry, error) {
	p := adapter.CleanCD2Path(dirRef.Path)
	entries, ok := f.dirs[p]
	if !ok {
		return nil, fmt.Errorf(`CD2_LIST_ERROR: rpc error: code = NotFound desc = get_subfiles of %q error: not found under "/"`, p)
	}
	return entries, nil
}

func (f *fakeCD2Lister) ListDirWithOptions(ctx context.Context, dirRef storage.BackendRef, _ bool) ([]adapter.Entry, error) {
	return f.ListDir(ctx, dirRef)
}

func TestCD2SettingsSyncsMountPrefixAndHealsLegacyStalePrefix(t *testing.T) {
	srv, h, _, _ := setupTestServer(t)

	// Simulate legacy DB state: RootPath was saved as /115open while
	// P115MountPrefix stayed on default /115 and poisoned cd2_cid_path_cache.
	if err := srv.store.SetJSON("cd2_settings", CD2Settings{
		Enabled:         true,
		Address:         "http://cd2:19798",
		RootPath:        "/115open",
		P115MountPrefix: "/115",
		MinIntervalMs:   350,
	}); err != nil {
		t.Fatal(err)
	}
	srv.saveCIDPathCacheEntry("999", "/115/最近接收/云锦/解压输出/2026-12-12")

	loaded := srv.loadCD2Settings()
	if loaded.P115MountPrefix != "/115open" {
		t.Fatalf("expected legacy P115MountPrefix self-healed to /115open, got %q", loaded.P115MountPrefix)
	}
	if p, exact := resolveCIDToCD2Path("999", loombridge.State{}, loaded, srv.loadCIDPathCache()); exact || p != "" {
		t.Fatalf("stale /115 cache entry must be ignored when mount prefix is /115open, got (%q, %v)", p, exact)
	}

	// Updating root_path to a subfolder derives the top-level mount segment and clears CID cache.
	rec := doReq(t, h, http.MethodPut, "/api/v1/settings", map[string]any{
		"cd2": map[string]any{
			"root_path": "/115云盘/Media",
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/settings failed: %d %s", rec.Code, rec.Body.String())
	}
	after := srv.loadCD2Settings()
	if after.P115MountPrefix != "/115云盘" {
		t.Fatalf("expected P115MountPrefix derived from root_path to be /115云盘, got %q", after.P115MountPrefix)
	}
	if cache := srv.loadCIDPathCache(); len(cache) != 0 {
		t.Fatalf("expected cd2_cid_path_cache cleared on root_path change, got %+v", cache)
	}
}

func TestResolveCD2PathFromBreadcrumbsAutoDiscoversMountPrefix(t *testing.T) {
	srv, _, _, _ := setupTestServer(t)
	if err := srv.store.SetJSON("cd2_settings", CD2Settings{
		Enabled:         true,
		Address:         "http://cd2:19798",
		RootPath:        "/115",
		P115MountPrefix: "/115",
		MinIntervalMs:   350,
	}); err != nil {
		t.Fatal(err)
	}

	lister := &fakeCD2Lister{
		dirs: map[string][]adapter.Entry{
			"/": {
				{Name: "aliyun", Kind: "dir", BackendRef: storage.BackendRef{Path: "/aliyun"}},
				{Name: "115open", Kind: "dir", BackendRef: storage.BackendRef{Path: "/115open"}},
			},
			"/115open":      {{Name: "最近接收", Kind: "dir", BackendRef: storage.BackendRef{Path: "/115open/最近接收"}}},
			"/115open/最近接收": {{Name: "云锦", Kind: "dir", BackendRef: storage.BackendRef{Path: "/115open/最近接收/云锦"}}},
			"/115open/最近接收/云锦/解压输出/2026-12-12": {{Name: "demo.mkv", Kind: "file", BackendRef: storage.BackendRef{Path: "/115open/最近接收/云锦/解压输出/2026-12-12/demo.mkv"}}},
		},
	}

	ctx := context.Background()
	cd2St := srv.loadCD2Settings()
	gotPath, mountPrefix, exact := resolveCD2PathFromBreadcrumbs(ctx, lister, cd2St, []string{"最近接收", "云锦", "解压输出", "2026-12-12"})
	wantPath := "/115open/最近接收/云锦/解压输出/2026-12-12"
	if !exact || gotPath != wantPath || mountPrefix != "/115open" {
		t.Fatalf("resolveCD2PathFromBreadcrumbs = (%q, %q, %v), want (%q, %q, true)", gotPath, mountPrefix, exact, wantPath, "/115open")
	}

	srv.persistDiscoveredCD2MountPrefix(ctx, lister, mountPrefix)
	healed := srv.loadCD2Settings()
	if healed.P115MountPrefix != "/115open" || healed.RootPath != "/115open" {
		t.Fatalf("expected persisted discovered mount prefix /115open, got %+v", healed)
	}

	fallback := resolveFallbackCD2BaseDir(ctx, lister, CD2Settings{RootPath: "/missing", P115MountPrefix: "/missing"}, "extract")
	if fallback != "/115open" {
		t.Fatalf("expected fallback base dir /115open, got %q", fallback)
	}
}
