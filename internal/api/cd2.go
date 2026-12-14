package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/cd2"
	"github.com/zaiwuli/loom-sorter/internal/external"
	"github.com/zaiwuli/loom-sorter/internal/loombridge"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// CD2Settings stores CloudDrive2 gRPC connection settings in kv_settings.
// Secrets are AES-256-GCM sealed and never echoed back to clients.
type CD2Settings struct {
	Enabled         bool   `json:"enabled"`
	Address         string `json:"address"`
	Username        string `json:"username"`
	PasswordSealed  string `json:"password_sealed,omitempty"`
	APITokenSealed  string `json:"api_token_sealed,omitempty"`
	RootPath        string `json:"root_path"`
	LibraryRoot     string `json:"library_root"`
	P115MountPrefix string `json:"p115_mount_prefix"`
	LoomExtractPath string `json:"loom_extract_path,omitempty"`
	LoomOfflinePath string `json:"loom_offline_path,omitempty"`
	MinIntervalMs   int    `json:"min_interval_ms"`
}

// PluginState holds persistent toggle and per-plugin config for MoviePilot-style plugin cards.
type PluginState struct {
	Enabled bool           `json:"enabled"`
	Config  map[string]any `json:"config,omitempty"`
}

func defaultPluginStates() map[string]PluginState {
	return map[string]PluginState{
		"dir_sorter":   {Enabled: true, Config: map[string]any{"default_backend": "auto", "max_dirs": 80, "max_items": 1500}},
		"loom_bridge":  {Enabled: true, Config: map[string]any{"auto_filter_pending": true}},
		"tree_offline": {Enabled: true, Config: map[string]any{"default_root_ref": "0"}},
		"date_folder":  {Enabled: true, Config: map[string]any{"keep_days": 30}},
		"rules_engine": {Enabled: true},
		"cd2_conn":     {Enabled: false},
		"p115_conn":    {Enabled: true},
		"local_ext":    {Enabled: true},
	}
}

func cd2MountRoot(p string) string {
	clean := adapter.CleanCD2Path(p)
	if clean == "/" {
		return "/"
	}
	trimmed := strings.TrimPrefix(clean, "/")
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if trimmed == "" {
		return "/"
	}
	return "/" + trimmed
}

func cd2PathWithin(p, prefix string) bool {
	p = adapter.CleanCD2Path(p)
	prefix = adapter.CleanCD2Path(prefix)
	if prefix == "/" {
		return true
	}
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

func isCD2NotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "notfound") || strings.Contains(msg, "not found") || strings.Contains(msg, "no such file")
}

func (s *Server) loadCD2SettingsRaw() CD2Settings {
	st := CD2Settings{
		RootPath:      "/115",
		MinIntervalMs: 350,
	}
	_, _ = s.store.GetJSON("cd2_settings", &st)
	if strings.TrimSpace(st.RootPath) == "" {
		st.RootPath = "/"
	}
	st.RootPath = adapter.CleanCD2Path(st.RootPath)
	if strings.TrimSpace(st.LibraryRoot) != "" {
		st.LibraryRoot = adapter.CleanCD2Path(st.LibraryRoot)
	} else {
		st.LibraryRoot = ""
	}
	if strings.TrimSpace(st.P115MountPrefix) == "" {
		st.P115MountPrefix = cd2MountRoot(st.RootPath)
	}
	st.P115MountPrefix = adapter.CleanCD2Path(st.P115MountPrefix)
	// Self-heal legacy saved settings where RootPath was updated via the UI
	// (e.g. "/115open") while P115MountPrefix remained stuck on default "/115".
	if st.P115MountPrefix == "/115" && st.RootPath != "/" && !cd2PathWithin(st.RootPath, "/115") {
		st.P115MountPrefix = cd2MountRoot(st.RootPath)
	}
	if strings.TrimSpace(st.LoomExtractPath) != "" {
		st.LoomExtractPath = adapter.CleanCD2Path(st.LoomExtractPath)
	}
	if strings.TrimSpace(st.LoomOfflinePath) != "" {
		st.LoomOfflinePath = adapter.CleanCD2Path(st.LoomOfflinePath)
	}
	if st.MinIntervalMs < 50 {
		st.MinIntervalMs = 350
	}
	return st
}

func (s *Server) loadCD2Settings() CD2Settings {
	st := s.loadCD2SettingsRaw()
	if st.LibraryRoot == "" {
		st.LibraryRoot = st.RootPath
	}
	return st
}

func (s *Server) loadPluginStates() map[string]PluginState {
	out := defaultPluginStates()
	var saved map[string]PluginState
	if ok, _ := s.store.GetJSON("plugin_settings", &saved); ok && len(saved) > 0 {
		for k, v := range saved {
			if def, exists := out[k]; exists {
				merged := PluginState{Enabled: v.Enabled, Config: map[string]any{}}
				for ck, cv := range def.Config {
					merged.Config[ck] = cv
				}
				for ck, cv := range v.Config {
					merged.Config[ck] = cv
				}
				out[k] = merged
			} else {
				out[k] = v
			}
		}
	}
	// Reflect actual CD2 enabled state onto cd2_conn plugin card
	cd2St := s.loadCD2Settings()
	if ps, ok := out["cd2_conn"]; ok {
		ps.Enabled = cd2St.Enabled && strings.TrimSpace(cd2St.Address) != ""
		out["cd2_conn"] = ps
	}
	return out
}

func (s *Server) handleGetPlugins(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"plugins": s.loadPluginStates(),
	})
}

func (s *Server) handleSavePlugin(w http.ResponseWriter, r *http.Request) {
	pluginID := strings.TrimSpace(r.PathValue("id"))
	if pluginID == "" {
		writeErr(w, http.StatusBadRequest, "PLUGIN_ID_REQUIRED", "缺少插件 ID")
		return
	}
	var body struct {
		Enabled *bool          `json:"enabled"`
		Config  map[string]any `json:"config"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	states := s.loadPluginStates()
	cur := states[pluginID]
	if body.Enabled != nil {
		cur.Enabled = *body.Enabled
	}
	if body.Config != nil {
		if cur.Config == nil {
			cur.Config = map[string]any{}
		}
		for k, v := range body.Config {
			cur.Config[k] = v
		}
	}
	states[pluginID] = cur
	if err := s.store.SetJSON("plugin_settings", states); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	// Sync cd2_conn toggle directly to CD2Settings.Enabled
	if pluginID == "cd2_conn" && body.Enabled != nil {
		cd2St := s.loadCD2SettingsRaw()
		cd2St.Enabled = *body.Enabled
		_ = s.store.SetJSON("cd2_settings", cd2St)
		s.reloadBackends()
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": pluginID, "state": cur, "plugins": states})
}

// handleTestCD2 tests a CloudDrive2 gRPC connection without mutating saved settings.
func (s *Server) handleTestCD2(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Address       string `json:"address"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		APIToken      string `json:"api_token"`
		RootPath      string `json:"root_path"`
		MinIntervalMs int    `json:"min_interval_ms"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	saved := s.loadCD2Settings()
	addr := strings.TrimSpace(body.Address)
	if addr == "" {
		addr = saved.Address
	}
	if addr == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    false,
			"error": "请先填写 CloudDrive2 gRPC 地址（例如 http://192.168.1.10:19798）",
		})
		return
	}
	sameHost := strings.TrimSpace(body.Address) == "" || strings.EqualFold(addr, strings.TrimSpace(saved.Address))
	user := strings.TrimSpace(body.Username)
	if user == "" && sameHost {
		user = saved.Username
	}
	pass := body.Password
	if pass == "" && sameHost && saved.PasswordSealed != "" {
		pass, _ = s.store.Unseal(saved.PasswordSealed)
	}
	tok := strings.TrimSpace(body.APIToken)
	if tok == "" && sameHost && saved.APITokenSealed != "" && body.Password == "" {
		tok, _ = s.store.Unseal(saved.APITokenSealed)
	}
	rootPath := strings.TrimSpace(body.RootPath)
	if rootPath == "" {
		rootPath = saved.RootPath
	}
	rootPath = adapter.CleanCD2Path(rootPath)

	cli, err := cd2.NewClient(cd2.Config{
		Address:       addr,
		Username:      user,
		Password:      pass,
		APIToken:      tok,
		MinIntervalMs: body.MinIntervalMs,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer cli.Close()

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	info, err := cli.GetSystemInfo(ctx)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	files, listErr := cli.GetSubFiles(ctx, rootPath, false)
	if listErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":           false,
			"is_login":     info.IsLogin,
			"user_name":    info.UserName,
			"system_ready": info.SystemReady,
			"root_path":    rootPath,
			"error":        listErr.Error(),
		})
		return
	}
	sampleDirs := make([]string, 0, 8)
	for _, f := range files {
		if (f.IsDirectory || f.FileType == 0) && len(sampleDirs) < 8 {
			sampleDirs = append(sampleDirs, f.Name)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"is_login":     info.IsLogin,
		"user_name":    info.UserName,
		"system_ready": info.SystemReady,
		"root_path":    rootPath,
		"entry_count":  len(files),
		"sample_dirs":  sampleDirs,
	})
}

// handlePreviewTextTree parses an exported 115 directory tree text and immediately runs
// zero-request rule evaluation + target tree aggregation for offline preview.
func (s *Server) handlePreviewTextTree(w http.ResponseWriter, r *http.Request) {
	var rawTree []byte
	rootRef := strings.TrimSpace(r.URL.Query().Get("root_ref"))
	libraryRoot := strings.TrimSpace(r.URL.Query().Get("library_root"))
	var overrides []storage.PlanOverride

	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body struct {
			TreeText    string                 `json:"tree_text"`
			RootRef     string                 `json:"root_ref"`
			LibraryRoot string                 `json:"library_root"`
			Overrides   []storage.PlanOverride `json:"overrides"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024*1024)).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
		rawTree = []byte(body.TreeText)
		if strings.TrimSpace(body.RootRef) != "" {
			rootRef = strings.TrimSpace(body.RootRef)
		}
		if strings.TrimSpace(body.LibraryRoot) != "" {
			libraryRoot = strings.TrimSpace(body.LibraryRoot)
		}
		overrides = body.Overrides
	} else {
		var err error
		rawTree, err = io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "READ_ERROR", err.Error())
			return
		}
	}
	if len(strings.TrimSpace(string(rawTree))) == 0 {
		writeErr(w, http.StatusBadRequest, "TREE_TEXT_REQUIRED", "请粘贴或上传 115 导出的目录树文本")
		return
	}
	if rootRef == "" {
		rootRef = "0"
	}
	rs, _, _ := s.currentRuleSet()
	snap, err := external.Parse115ExportTextTree(rawTree, rootRef, rs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "TEXT_TREE_PARSE_ERROR", err.Error())
		return
	}
	if err := s.store.SaveSnapshot(snap); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	built, autoSafe, autoReason, err := s.buildLivePlan(r.Context(), snap, libraryRoot, overrides)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PREVIEW_BUILD_ERROR", err.Error())
		return
	}
	tree := buildTargetTree(built.Decisions, built.Plan.Conflicts)
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshot_id":      snap.ID,
		"item_count":       snap.ItemCount,
		"library_root":     built.Plan.LibraryRoot,
		"plan":             built.Plan,
		"decisions":        built.Decisions,
		"target_tree":      tree,
		"auto_safe":        autoSafe,
		"auto_safe_reason": autoReason,
	})
}

func (s *Server) loadCIDPathCache() map[string]string {
	m := map[string]string{}
	_, _ = s.store.GetJSON("cd2_cid_path_cache", &m)
	return m
}

func (s *Server) saveCIDPathCacheEntry(cid, cd2Path string) {
	cid = strings.TrimSpace(cid)
	cd2Path = adapter.CleanCD2Path(cd2Path)
	if cid == "" || cid == "0" || cd2Path == "" {
		return
	}
	m := s.loadCIDPathCache()
	m[cid] = cd2Path
	_ = s.store.SetJSON("cd2_cid_path_cache", m)
}

func (s *Server) deleteCIDPathCacheEntry(cid string) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return
	}
	m := s.loadCIDPathCache()
	if _, ok := m[cid]; ok {
		delete(m, cid)
		_ = s.store.SetJSON("cd2_cid_path_cache", m)
	}
}

func (s *Server) clearCIDPathCache() {
	_ = s.store.SetJSON("cd2_cid_path_cache", map[string]string{})
}

func resolveCIDToCD2Path(cid string, br loombridge.State, cd2St CD2Settings, cidCache map[string]string) (string, bool) {
	cid = strings.TrimSpace(cid)
	if cid == "" || cid == "0" {
		return "", false
	}
	if cached, ok := cidCache[cid]; ok && cached != "" {
		if cd2St.P115MountPrefix == "/" || cd2PathWithin(cached, cd2St.P115MountPrefix) {
			return cached, true
		}
	}
	if cid == br.ExtractOutputCID {
		if cd2St.LoomExtractPath != "" {
			return cd2St.LoomExtractPath, true
		}
		if guessed := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.ExtractOutputName); guessed != "" {
			return guessed, false
		}
	}
	if cid == br.OfflineCID {
		if cd2St.LoomOfflinePath != "" {
			return cd2St.LoomOfflinePath, true
		}
		if guessed := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.OfflineName); guessed != "" {
			return guessed, false
		}
	}
	if cid == br.CloudRootCID && br.CloudRootName != "" {
		return adapter.CleanCD2Path(path.Join(cd2St.P115MountPrefix, br.CloudRootName)), false
	}
	return "", false
}

// resolveLoomTaskCD2Static maps a Loom cloud task to a CD2 path with ZERO remote API calls,
// using cached CID->path mappings, configured paths, and auto-borrowed Loom folder names.
func (s *Server) resolveLoomTaskCD2Static(t loombridge.LoomTask, br loombridge.State, cd2St CD2Settings, cidCache map[string]string) (cd2Path string, exact bool) {
	if t.ResolvedBackend == "local" {
		return "", false
	}
	cid := strings.TrimSpace(t.TargetCID)
	if cid == "" || cid == "0" {
		cid = strings.TrimSpace(t.ResolvedRef)
	}
	if p, exact := resolveCIDToCD2Path(cid, br, cd2St, cidCache); p != "" {
		return p, exact
	}
	if t.Kind == "extract" {
		if cd2St.LoomExtractPath != "" {
			return cd2St.LoomExtractPath, false
		}
		if guessed := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.ExtractOutputName); guessed != "" {
			return guessed, false
		}
	}
	if t.Kind != "extract" {
		if cd2St.LoomOfflinePath != "" {
			return cd2St.LoomOfflinePath, false
		}
		if guessed := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.OfflineName); guessed != "" {
			return guessed, false
		}
	}
	return "", false
}

func guessLoomCD2Subdir(mountPrefix, cloudRootName, subName string) string {
	subName = strings.TrimSpace(subName)
	if subName == "" {
		return ""
	}
	parts := []string{mountPrefix}
	if rn := strings.TrimSpace(cloudRootName); rn != "" && !strings.EqualFold(rn, subName) {
		parts = append(parts, rn)
	}
	parts = append(parts, subName)
	return adapter.CleanCD2Path(path.Join(parts...))
}

type cd2DirLister interface {
	ListDir(ctx context.Context, dirRef storage.BackendRef) ([]adapter.Entry, error)
	ListDirWithOptions(ctx context.Context, dirRef storage.BackendRef, forceRefresh bool) ([]adapter.Entry, error)
}

func discoverCD2MountCandidates(ctx context.Context, cd2BE cd2DirLister, cd2St CD2Settings) []string {
	var candidates []string
	seen := map[string]bool{}
	add := func(p string) {
		p = adapter.CleanCD2Path(p)
		if p == "/" || seen[p] {
			return
		}
		seen[p] = true
		candidates = append(candidates, p)
	}
	if cd2St.P115MountPrefix != "" {
		add(cd2St.P115MountPrefix)
	}
	if cd2St.RootPath != "" {
		add(cd2MountRoot(cd2St.RootPath))
	}
	rootEntries, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: "/"})
	if err == nil {
		var preferred, others []string
		for _, e := range rootEntries {
			if e.Kind != "dir" {
				continue
			}
			mp := adapter.CleanCD2Path(e.BackendRef.Path)
			if mp == "/" && strings.TrimSpace(e.Name) != "" {
				mp = adapter.CleanCD2Path("/" + strings.TrimSpace(e.Name))
			}
			if mp == "/" || seen[mp] {
				continue
			}
			if strings.Contains(strings.ToLower(path.Base(mp)), "115") {
				preferred = append(preferred, mp)
			} else {
				others = append(others, mp)
			}
		}
		for _, mp := range preferred {
			add(mp)
		}
		for _, mp := range others {
			add(mp)
		}
	}
	return candidates
}

// resolveCD2PathFromBreadcrumbs maps 115 relative breadcrumb segments onto an
// existing CloudDrive2 mount prefix. It tries the configured prefix first and
// falls back to auto-discovering mounts under "/" if the configured prefix does
// not exist in CD2.
func resolveCD2PathFromBreadcrumbs(ctx context.Context, cd2BE cd2DirLister, cd2St CD2Settings, relSegs []string) (resolvedPath string, mountPrefix string, exact bool) {
	candidates := discoverCD2MountCandidates(ctx, cd2BE, cd2St)
	for _, prefix := range candidates {
		full := adapter.CleanCD2Path(path.Join(append([]string{prefix}, relSegs...)...))
		if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: full}); err == nil {
			return full, prefix, true
		}
	}
	// If the leaf folder was freshly created and not yet in CD2's cache, verify
	// which mount contains the top-level 115 folder and refresh the parent once.
	if len(relSegs) > 0 {
		for _, prefix := range candidates {
			firstPath := adapter.CleanCD2Path(path.Join(prefix, relSegs[0]))
			if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: firstPath}); err != nil {
				continue
			}
			full := adapter.CleanCD2Path(path.Join(append([]string{prefix}, relSegs...)...))
			parentDir := adapter.CleanCD2Path(path.Dir(full))
			_, _ = cd2BE.ListDirWithOptions(ctx, storage.BackendRef{Path: parentDir}, true)
			if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: full}); err == nil {
				return full, prefix, true
			}
			// Walk upward to the deepest existing ancestor under the confirmed mount.
			for cur := parentDir; cur != "/" && cd2PathWithin(cur, prefix); cur = adapter.CleanCD2Path(path.Dir(cur)) {
				if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: cur}); err == nil {
					return cur, prefix, false
				}
				if cur == prefix {
					break
				}
			}
			return prefix, prefix, false
		}
	}
	return "", "", false
}

func (s *Server) persistDiscoveredCD2MountPrefix(ctx context.Context, cd2BE cd2DirLister, discovered string) {
	discovered = cd2MountRoot(discovered)
	if discovered == "" || discovered == "/" {
		return
	}
	cur := s.loadCD2SettingsRaw()
	if cur.P115MountPrefix == discovered {
		return
	}
	// Only auto-heal when the previously stored prefix is missing or invalid in CD2.
	if cur.P115MountPrefix != "" && cur.P115MountPrefix != "/" {
		if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: cur.P115MountPrefix}); err == nil || !isCD2NotFoundError(err) {
			return
		}
	}
	cur.P115MountPrefix = discovered
	if cur.RootPath == "/115" && discovered != "/115" {
		cur.RootPath = discovered
	}
	_ = s.store.SetJSON("cd2_settings", cur)
}

func resolveFallbackCD2BaseDir(ctx context.Context, cd2BE cd2DirLister, cd2St CD2Settings, taskKind string) string {
	var candidates []string
	if taskKind == "extract" && cd2St.LoomExtractPath != "" {
		candidates = append(candidates, cd2St.LoomExtractPath)
	} else if taskKind != "extract" && cd2St.LoomOfflinePath != "" {
		candidates = append(candidates, cd2St.LoomOfflinePath)
	}
	if cd2St.RootPath != "" {
		candidates = append(candidates, cd2St.RootPath)
	}
	candidates = append(candidates, discoverCD2MountCandidates(ctx, cd2BE, cd2St)...)
	seen := map[string]bool{}
	for _, dir := range candidates {
		dir = adapter.CleanCD2Path(dir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if _, err := cd2BE.ListDir(ctx, storage.BackendRef{Path: dir}); err == nil {
			return dir
		}
	}
	return "/"
}

// handleResolveLoomTaskCD2 resolves a Loom task's cloud target to an exact CD2 path ON DEMAND (only when user clicks).
// Strategy:
//  1. Zero-request cache or direct path mapping (validated against CD2; stale NotFound entries are evicted).
//  2. If 115 is connected and task has a numeric CID, issue 1 lightweight breadcrumb lookup, verify/auto-detect the CD2 mount prefix, and cache CID->CD2 path.
//  3. Pure CD2 cache fallback (0 115 calls): check CD2 extract/offline folder cache for a subfolder matching the task title.
func (s *Server) handleResolveLoomTaskCD2(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(r.PathValue("id"))
	if taskID == "" {
		writeErr(w, http.StatusBadRequest, "TASK_ID_REQUIRED", "缺少任务 ID")
		return
	}
	var br loombridge.State
	if s.bridge != nil {
		br, _ = s.bridge.SyncIfChanged(r.Context())
	}
	linkCfg := s.loadLoomLinkConfig()
	br = s.effectiveLoomMeta(br, linkCfg)
	allTasks := s.mergedLoomTasks(br)
	var task *loombridge.LoomTask
	for i := range allTasks {
		if fmt.Sprintf("%d", allTasks[i].ID) == taskID {
			cp := allTasks[i]
			task = &cp
			break
		}
	}
	if task == nil {
		writeErr(w, http.StatusNotFound, "TASK_NOT_FOUND", "未找到该 Loom 任务")
		return
	}
	if task.ResolvedBackend == "local" && task.ResolvedRef != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"backend": "local",
			"ref":     task.ResolvedRef,
			"exact":   true,
			"source":  "local_path",
		})
		return
	}

	s.mu.RLock()
	cd2BE := s.cd2BE
	p115BE := s.p115BE
	s.mu.RUnlock()
	if cd2BE == nil {
		// Fall back to p115 direct if CD2 is not connected
		writeJSON(w, http.StatusOK, map[string]any{
			"backend": "p115",
			"ref":     task.ResolvedRef,
			"exact":   task.ResolvedRef != "",
			"source":  "p115_fallback",
		})
		return
	}

	cd2St := s.loadCD2Settings()
	cidCache := s.loadCIDPathCache()
	cid := strings.TrimSpace(task.TargetCID)
	if cid == "" || cid == "0" {
		cid = strings.TrimSpace(task.ResolvedRef)
	}

	// Tier 1: static mapping / SQLite CID->path cache (validated against CD2 cache)
	if p, exact := s.resolveLoomTaskCD2Static(*task, br, cd2St, cidCache); exact && p != "" {
		if _, err := cd2BE.ListDir(r.Context(), storage.BackendRef{Path: p}); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"backend": "cd2",
				"ref":     p,
				"exact":   true,
				"source":  "cd2_cache_map",
			})
			return
		} else if isCD2NotFoundError(err) && cid != "" && cid != "0" {
			s.deleteCIDPathCacheEntry(cid)
		}
	}

	// Tier 2: 1 lightweight 115 breadcrumb lookup -> map onto a verified CD2 mount prefix & cache
	if p115BE != nil && cid != "" && cid != "0" {
		_, rawBC, err := p115BE.ListDirWithBreadcrumbs(r.Context(), storage.BackendRef{FID: cid})
		if err == nil && len(rawBC) > 0 {
			relSegs := make([]string, 0, len(rawBC))
			for _, seg := range rawBC {
				if seg.CID == "0" || strings.TrimSpace(seg.Name) == "" {
					continue
				}
				relSegs = append(relSegs, strings.TrimSpace(seg.Name))
			}
			if mapped, detectedPrefix, exact := resolveCD2PathFromBreadcrumbs(r.Context(), cd2BE, cd2St, relSegs); mapped != "" {
				if detectedPrefix != "" {
					s.persistDiscoveredCD2MountPrefix(r.Context(), cd2BE, detectedPrefix)
					cd2St = s.loadCD2Settings()
				}
				if exact {
					s.saveCIDPathCacheEntry(cid, mapped)
					writeJSON(w, http.StatusOK, map[string]any{
						"backend": "cd2",
						"ref":     mapped,
						"exact":   true,
						"source":  "p115_breadcrumb_cached",
					})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"backend": "cd2",
					"ref":     mapped,
					"exact":   false,
					"source":  "p115_breadcrumb_parent",
					"hint":    "未在 CD2 找到精确子目录，已定位到上级目录，请在列表中点击进入",
				})
				return
			}
		}
	}

	// Tier 3: Pure CD2 cache search (0 115 calls!) inside a verified extract/offline/root folder
	baseDir := resolveFallbackCD2BaseDir(r.Context(), cd2BE, cd2St, task.Kind)
	titleNorm := strings.ToLower(strings.TrimSpace(task.Title))
	// Strip common archive extension from extract task title for folder matching
	for _, ext := range []string{".zip", ".rar", ".7z", ".tar.gz", ".tgz", ".tar"} {
		titleNorm = strings.TrimSuffix(titleNorm, ext)
	}
	if titleNorm != "" {
		matchEntry := func(entries []adapter.Entry) (adapter.Entry, bool) {
			for _, e := range entries {
				if e.Kind != "dir" {
					continue
				}
				eNorm := strings.ToLower(strings.TrimSpace(e.Name))
				if eNorm == titleNorm || (len(eNorm) >= 4 && len(titleNorm) >= 4 && (strings.Contains(eNorm, titleNorm) || strings.Contains(titleNorm, eNorm))) {
					return e, true
				}
			}
			return adapter.Entry{}, false
		}
		cacheableCID := strings.TrimSpace(task.TargetCID) != "" && strings.TrimSpace(task.TargetCID) != "0" && cid != br.ExtractOutputCID && cid != br.OfflineCID && cid != br.CloudRootCID
		// First check CD2 cache (0 upstream 115 calls); if brand-new Loom extract isn't cached yet, refresh just this 1 parent folder once.
		if entries, err := cd2BE.ListDir(r.Context(), storage.BackendRef{Path: baseDir}); err == nil {
			if e, ok := matchEntry(entries); ok {
				if cacheableCID {
					s.saveCIDPathCacheEntry(cid, e.BackendRef.Path)
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"backend": "cd2",
					"ref":     e.BackendRef.Path,
					"exact":   true,
					"source":  "cd2_title_match",
				})
				return
			}
		}
		if entries, err := cd2BE.ListDirWithOptions(r.Context(), storage.BackendRef{Path: baseDir}, true); err == nil {
			if e, ok := matchEntry(entries); ok {
				if cacheableCID {
					s.saveCIDPathCacheEntry(cid, e.BackendRef.Path)
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"backend": "cd2",
					"ref":     e.BackendRef.Path,
					"exact":   true,
					"source":  "cd2_title_match_fresh",
				})
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"backend": "cd2",
		"ref":     baseDir,
		"exact":   false,
		"source":  "cd2_parent_dir",
		"hint":    "未精确匹配到任务子目录，已定位到 CD2 对应上级目录，请在列表中点击进入",
	})
}
