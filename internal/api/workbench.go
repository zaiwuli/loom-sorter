package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/loombridge"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/scanner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type cachedPreviewSnap struct {
	Snap      storage.Snapshot
	ScannedAt time.Time
}

type BrowseBreadcrumb struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

type BrowseQuickRoot struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Backend string `json:"backend"`
	Ref     string `json:"ref"`
	Source  string `json:"source"` // loom | sorter
}

type BrowseEntry struct {
	StableKey    string `json:"stable_key"`
	Name         string `json:"name"`
	Kind         string `json:"kind"` // dir | file
	Ref          string `json:"ref"`
	ParentRef    string `json:"parent_ref"`
	RelPath      string `json:"rel_path"`
	Size         int64  `json:"size"`
	Mtime        string `json:"mtime,omitempty"`
	SHA1         string `json:"sha1,omitempty"`
	FolderPolicy string `json:"folder_policy,omitempty"` // KEEP_WHOLE | UNPACK | STAGING
	Locked       bool   `json:"locked,omitempty"`
}

type TargetTreeItem struct {
	UnitID         string `json:"unit_id"`
	StableKey      string `json:"stable_key"`
	Kind           string `json:"kind"`
	RelPath        string `json:"rel_path"`
	NameBefore     string `json:"name_before"`
	NameAfter      string `json:"name_after"`
	Size           int64  `json:"size"`
	Action         string `json:"action"`
	Tier           string `json:"tier"`
	RuleID         string `json:"rule_id"`
	FolderPolicy   string `json:"folder_policy,omitempty"`
	BundleKind     string `json:"bundle_kind,omitempty"`
	ReviewRequired bool   `json:"review_required,omitempty"`
	Locked         bool   `json:"locked,omitempty"`
	Override       string `json:"override,omitempty"`
}

type TargetTreeNode struct {
	TargetDir     string           `json:"target_dir"`
	Count         int              `json:"count"`
	TotalBytes    int64            `json:"total_bytes"`
	Actions       map[string]int   `json:"actions"`
	ReviewCount   int              `json:"review_count"`
	ConflictCount int              `json:"conflict_count"`
	Items         []TargetTreeItem `json:"items"`
}

func (s *Server) folderPolicyMap(backend string) map[string]string {
	list, err := s.store.ListFolderPolicies(backend)
	if err != nil || len(list) == 0 {
		return nil
	}
	m := make(map[string]string, len(list))
	for _, p := range list {
		m[p.FolderKey] = p.Policy
	}
	return m
}

func (s *Server) activeLockedRefs(ctx context.Context, backend string) map[string]bool {
	locked := map[string]bool{}
	if backend == "local" {
		if s.bridge != nil {
			for _, t := range s.bridge.State().ActiveTasks {
				if t.ResolvedBackend == "local" && t.ResolvedRef != "" {
					locked[t.ResolvedRef] = true
				}
			}
		}
		return locked
	}
	cids := map[string]bool{}
	if s.bridge != nil {
		st := s.bridge.State()
		for _, cid := range st.ActiveLockedCIDs {
			cids[cid] = true
		}
	}
	if st, err := s.handoff.FetchLoomStatus(ctx); err == nil && st != nil {
		for _, cid := range st.P115.ActiveOfflineCIDs {
			cids[cid] = true
		}
	}
	for _, cid := range s.fetchLinkedLoomLocks(ctx) {
		cids[cid] = true
	}
	if backend == "p115" {
		return cids
	}
	if backend == "cd2" {
		var br loombridge.State
		if s.bridge != nil {
			br = s.bridge.State()
		}
		effMeta := s.effectiveLoomMeta(br, s.loadLoomLinkConfig())
		cd2St := s.loadCD2Settings()
		cidCache := s.loadCIDPathCache()
		for cid := range cids {
			if p, _ := resolveCIDToCD2Path(cid, effMeta, cd2St, cidCache); p != "" {
				locked[p] = true
			}
		}
		for _, t := range br.ActiveTasks {
			if p, _ := s.resolveLoomTaskCD2Static(t, effMeta, cd2St, cidCache); p != "" {
				locked[p] = true
			}
		}
	}
	return locked
}

func (s *Server) quickRootsFor(backend string) []BrowseQuickRoot {
	st := s.loadAppSettings()
	var roots []BrowseQuickRoot
	seen := map[string]bool{}
	add := func(key, label, ref, src string) {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return
		}
		seen[ref] = true
		roots = append(roots, BrowseQuickRoot{
			Key:     key,
			Label:   label,
			Backend: backend,
			Ref:     ref,
			Source:  src,
		})
	}
	if backend == "cd2" {
		cd2St := s.loadCD2Settings()
		add("cd2_root", "115 默认目录", cd2St.RootPath, "cd2")
		if cd2St.LoomExtractPath != "" {
			add("cd2_loom_extract", "Loom 解压输出", cd2St.LoomExtractPath, "cd2")
		} else if s.bridge != nil {
			br := s.bridge.State()
			if g := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.ExtractOutputName); g != "" {
				add("cd2_loom_extract", "Loom 解压输出", g, "cd2")
			}
		}
		if cd2St.LoomOfflinePath != "" {
			add("cd2_loom_offline", "Loom 离线目录", cd2St.LoomOfflinePath, "cd2")
		} else if s.bridge != nil {
			br := s.bridge.State()
			if g := guessLoomCD2Subdir(cd2St.P115MountPrefix, br.CloudRootName, br.OfflineName); g != "" {
				add("cd2_loom_offline", "Loom 离线目录", g, "cd2")
			}
		}
		add("cd2_lib", "整理目标库", cd2St.LibraryRoot, "cd2")
		add("cd2_slash", "全部网盘 (/)", "/", "cd2")
		return roots
	}
	if s.bridge != nil {
		br := s.bridge.State()
		if br.Available {
			if backend == "p115" {
				name := "Loom 解压输出"
				if br.ExtractOutputName != "" {
					name = "Loom 解压: " + br.ExtractOutputName
				}
				add("loom_extract", name, br.ExtractOutputCID, "loom")
				rootName := br.CloudRootName
				if rootName == "" {
					rootName = "115 根目录"
				}
				add("loom_root", rootName, br.CloudRootCID, "loom")
				offName := br.OfflineName
				if offName == "" {
					offName = "离线下载"
				}
				add("loom_offline", offName, br.OfflineCID, "loom")
				add("loom_archive", "原包留存", br.OriginalArchiveCID, "loom")
			} else {
				add("loom_local_extract", "Loom 解压输出", br.LocalExtractOutput, "loom")
				add("loom_local_work", "Loom 工作目录", br.LocalWorkDir, "loom")
				add("loom_local_media", "Loom 媒体目录", br.LocalMediaRoot, "loom")
			}
		}
	}
	if backend == "p115" {
		add("sorter_lib", "媒体库根目录", st.P115LibraryRootCID, "sorter")
		add("p115_zero", "网盘根目录 (0)", "0", "sorter")
	} else {
		add("sorter_work", "工作目录", s.cfg.WorkDir, "sorter")
		add("sorter_media", "本地媒体目录", st.LocalMediaRoot, "sorter")
		add("sorter_lib", "本地媒体库", st.LocalLibraryRoot, "sorter")
	}
	return roots
}

func (s *Server) handleGetLoomBridge(w http.ResponseWriter, r *http.Request) {
	if s.bridge == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "error": "桥接未初始化"})
		return
	}
	st, _ := s.bridge.SyncIfChanged(r.Context())
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleSyncLoomBridge(w http.ResponseWriter, r *http.Request) {
	linkCfg := s.loadLoomLinkConfig()
	pulled := 0
	if linkCfg.Enabled && linkCfg.LoomURL != "" {
		pulled = s.pullTasksFromLoomHTTP(r.Context(), linkCfg)
	}
	if s.bridge == nil {
		writeJSON(w, http.StatusOK, map[string]any{"available": linkCfg.Enabled && linkCfg.LoomURL != "", "synced_http_tasks": pulled})
		return
	}
	st := s.bridge.SyncNow(r.Context())
	s.applyLoomBridgeState(st)
	writeJSON(w, http.StatusOK, st)
}

type loomTaskSortState struct {
	SortStatus string `json:"sort_status"` // pending | sorted | ignored
	LastPlanID string `json:"last_plan_id,omitempty"`
	UpdatedAt  string `json:"updated_at,omitempty"`
}

func (s *Server) loadLoomTaskStates() map[string]loomTaskSortState {
	m := map[string]loomTaskSortState{}
	_, _ = s.store.GetJSON("loom_task_states", &m)
	return m
}

func (s *Server) saveLoomTaskState(taskID string, st loomTaskSortState) error {
	m := s.loadLoomTaskStates()
	if st.SortStatus == "" || st.SortStatus == "pending" {
		delete(m, taskID)
	} else {
		st.UpdatedAt = id.NowUTC()
		m[taskID] = st
	}
	return s.store.SetJSON("loom_task_states", m)
}

func (s *Server) handleListLoomTasks(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	hasP115BE := s.p115BE != nil
	cd2Connected := s.cd2BE != nil
	s.mu.RUnlock()
	p115St, p115Fresh := s.loomP115Status(r.Context())
	p115Connected := hasP115BE && p115Fresh && p115St != nil && p115St.Connected
	var br loombridge.State
	if s.bridge != nil {
		br, _ = s.bridge.SyncIfChanged(r.Context())
	}
	linkCfg := s.loadLoomLinkConfig()
	if linkCfg.Enabled && linkCfg.LoomURL != "" && !br.Available {
		_ = s.pullTasksFromLoomHTTP(r.Context(), linkCfg)
	}
	effMeta := s.effectiveLoomMeta(br, linkCfg)
	allTasks := s.mergedLoomTasks(br)
	available := br.Available || (linkCfg.Enabled && linkCfg.LoomURL != "")

	states := s.loadLoomTaskStates()
	cd2St := s.loadCD2Settings()
	cidCache := s.loadCIDPathCache()
	type taskItem struct {
		ID              int64  `json:"id"`
		Kind            string `json:"kind"`
		Title           string `json:"title"`
		Status          string `json:"status"`
		Stage           string `json:"stage"`
		Detail          string `json:"detail"`
		TargetCID       string `json:"target_cid"`
		CreatedAt       int64  `json:"created_at"`
		UpdatedAt       int64  `json:"updated_at"`
		ResolvedBackend string `json:"resolved_backend,omitempty"`
		ResolvedRef     string `json:"resolved_ref,omitempty"`
		ResolvedLabel   string `json:"resolved_label,omitempty"`
		CD2Path         string `json:"cd2_path,omitempty"`
		CD2Exact        bool   `json:"cd2_exact,omitempty"`
		SortStatus      string `json:"sort_status"`
		LastPlanID      string `json:"last_plan_id,omitempty"`
		SortedAt        string `json:"sorted_at,omitempty"`
		CanSort         bool   `json:"can_sort"`
	}
	items := make([]taskItem, 0, len(allTasks))
	stats := map[string]int{
		"total":        len(allTasks),
		"pending_sort": 0,
		"active":       0,
		"sorted":       0,
		"ignored":      0,
		"failed":       0,
	}
	for _, t := range allTasks {
		key := fmt.Sprintf("%d", t.ID)
		ss := states[key]
		sortStatus := ss.SortStatus
		if sortStatus == "" {
			sortStatus = "pending"
		}
		cd2Path, cd2Exact := "", false
		if cd2Connected && t.ResolvedBackend != "local" {
			cd2Path, cd2Exact = s.resolveLoomTaskCD2Static(t, effMeta, cd2St, cidCache)
		}
		canSort := t.Status == "done" && ((t.ResolvedBackend == "local" && t.ResolvedRef != "") || (t.ResolvedBackend != "local" && (cd2Path != "" || (t.ResolvedRef != "" && (p115Connected || cd2Connected)))))
		switch t.Status {
		case "running", "queued", "paused":
			stats["active"]++
		case "failed":
			stats["failed"]++
		case "done":
			switch sortStatus {
			case "sorted":
				stats["sorted"]++
			case "ignored":
				stats["ignored"]++
			default:
				stats["pending_sort"]++
			}
		}
		items = append(items, taskItem{
			ID:              t.ID,
			Kind:            t.Kind,
			Title:           t.Title,
			Status:          t.Status,
			Stage:           t.Stage,
			Detail:          t.Detail,
			TargetCID:       t.TargetCID,
			CreatedAt:       t.CreatedAt,
			UpdatedAt:       t.UpdatedAt,
			ResolvedBackend: t.ResolvedBackend,
			ResolvedRef:     t.ResolvedRef,
			ResolvedLabel:   t.ResolvedLabel,
			CD2Path:         cd2Path,
			CD2Exact:        cd2Exact,
			SortStatus:      sortStatus,
			LastPlanID:      ss.LastPlanID,
			SortedAt:        ss.UpdatedAt,
			CanSort:         canSort,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available":      available,
		"db_path":        br.DBPath,
		"loom_url":       linkCfg.LoomURL,
		"link_enabled":   linkCfg.Enabled && linkCfg.LoomURL != "",
		"error":          br.Error,
		"last_synced_at": br.LastSyncedAt,
		"p115_connected": p115Connected,
		"cd2_connected":  cd2Connected,
		"stats":          stats,
		"items":          items,
	})
}

func (s *Server) handleUpdateLoomTaskStatus(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimSpace(r.PathValue("id"))
	if taskID == "" {
		writeErr(w, http.StatusBadRequest, "TASK_ID_REQUIRED", "缺少任务 ID")
		return
	}
	var body struct {
		SortStatus string `json:"sort_status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	st := strings.TrimSpace(body.SortStatus)
	switch st {
	case "pending", "sorted", "ignored":
	default:
		writeErr(w, http.StatusBadRequest, "INVALID_STATUS", "sort_status 必须为 pending、sorted 或 ignored")
		return
	}
	if err := s.saveLoomTaskState(taskID, loomTaskSortState{SortStatus: st}); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": taskID, "sort_status": st})
}

func (s *Server) handleListFolderPolicies(w http.ResponseWriter, r *http.Request) {
	backend := strings.TrimSpace(r.URL.Query().Get("backend"))
	list, err := s.store.ListFolderPolicies(backend)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleUpsertFolderPolicy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Backend   string `json:"backend"`
		FolderKey string `json:"folder_key"`
		Name      string `json:"name"`
		RelPath   string `json:"rel_path"`
		Policy    string `json:"policy"`
		Note      string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	body.Backend = strings.TrimSpace(body.Backend)
	if body.Backend == "" {
		body.Backend = "local"
	}
	if body.Backend != "local" && body.Backend != "p115" && body.Backend != "cd2" {
		writeErr(w, http.StatusBadRequest, "INVALID_BACKEND", "backend 必须为 local、p115 或 cd2")
		return
	}
	body.FolderKey = strings.TrimSpace(body.FolderKey)
	if body.FolderKey == "" {
		writeErr(w, http.StatusBadRequest, "FOLDER_KEY_REQUIRED", "folder_key 不能为空")
		return
	}
	pol := strings.ToUpper(strings.TrimSpace(body.Policy))
	if pol == "" || pol == "AUTO" {
		if err := s.store.DeleteFolderPolicy(body.Backend, body.FolderKey); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "folder_key": body.FolderKey})
		return
	}
	switch pol {
	case storage.FolderPolicyKeepWhole, storage.FolderPolicyUnpack, storage.FolderPolicyStaging:
	default:
		writeErr(w, http.StatusBadRequest, "INVALID_POLICY", "policy 必须为 KEEP_WHOLE、UNPACK、STAGING 或 AUTO")
		return
	}
	saved, err := s.store.UpsertFolderPolicy(storage.FolderPolicy{
		Backend:   body.Backend,
		FolderKey: body.FolderKey,
		Name:      strings.TrimSpace(body.Name),
		RelPath:   strings.TrimSpace(body.RelPath),
		Policy:    pol,
		Note:      strings.TrimSpace(body.Note),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteFolderPolicy(w http.ResponseWriter, r *http.Request) {
	backend := strings.TrimSpace(r.URL.Query().Get("backend"))
	folderKey := strings.TrimSpace(r.URL.Query().Get("folder_key"))
	if folderKey == "" {
		var body struct {
			Backend   string `json:"backend"`
			FolderKey string `json:"folder_key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if backend == "" {
			backend = strings.TrimSpace(body.Backend)
		}
		folderKey = strings.TrimSpace(body.FolderKey)
	}
	if backend == "" {
		backend = "local"
	}
	if folderKey == "" {
		writeErr(w, http.StatusBadRequest, "FOLDER_KEY_REQUIRED", "folder_key 不能为空")
		return
	}
	if err := s.store.DeleteFolderPolicy(backend, folderKey); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleBrowse implements GET /api/v1/browse for directory navigation with breadcrumbs and folder_policy badges.
func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	backend := strings.TrimSpace(r.URL.Query().Get("backend"))
	if backend == "" {
		backend = "local"
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	quickRoots := s.quickRootsFor(backend)
	if ref == "" && len(quickRoots) > 0 {
		ref = quickRoots[0].Ref
	}

	policies := s.folderPolicyMap(backend)
	lockedRefs := s.activeLockedRefs(r.Context(), backend)

	if backend == "p115" {
		s.mu.RLock()
		p115BE := s.p115BE
		s.mu.RUnlock()
		if p115BE == nil {
			writeErr(w, http.StatusBadRequest, "P115_NOT_CONNECTED", "115 网盘未连接（请先在设置中完成与云锦的联动配对）")
			return
		}
		cid := strings.TrimPrefix(ref, "cid:")
		if cid == "" {
			cid = "0"
		}
		entries, rawBC, err := p115BE.ListDirWithBreadcrumbs(r.Context(), storage.BackendRef{FID: cid})
		if err != nil {
			writeErr(w, http.StatusBadRequest, "BROWSE_ERROR", err.Error())
			return
		}
		breadcrumbs := make([]BrowseBreadcrumb, 0, len(rawBC)+1)
		if len(rawBC) == 0 {
			breadcrumbs = append(breadcrumbs, BrowseBreadcrumb{Name: "115 网盘", Ref: "0"})
			if cid != "0" {
				breadcrumbs = append(breadcrumbs, BrowseBreadcrumb{Name: "CID " + cid, Ref: cid})
			}
		} else {
			for _, seg := range rawBC {
				name := seg.Name
				if seg.CID == "0" && name == "" {
					name = "115 网盘"
				}
				breadcrumbs = append(breadcrumbs, BrowseBreadcrumb{Name: name, Ref: seg.CID})
			}
		}
		parentRef := ""
		if len(breadcrumbs) >= 2 {
			parentRef = breadcrumbs[len(breadcrumbs)-2].Ref
		}
		curName := "115 网盘"
		if len(breadcrumbs) > 0 {
			curName = breadcrumbs[len(breadcrumbs)-1].Name
		}
		out := mapBrowseEntries(entries, policies, lockedRefs, true)
		writeJSON(w, http.StatusOK, map[string]any{
			"backend":      "p115",
			"current_ref":  cid,
			"current_name": curName,
			"parent_ref":   parentRef,
			"breadcrumbs":  breadcrumbs,
			"quick_roots":  quickRoots,
			"entries":      out,
		})
		return
	}

	if backend == "cd2" {
		s.mu.RLock()
		cd2BE := s.cd2BE
		s.mu.RUnlock()
		if cd2BE == nil {
			writeErr(w, http.StatusBadRequest, "CD2_NOT_CONNECTED", "CloudDrive2 未连接（请先在「CloudDrive2 连接」插件卡片中配置并启用）")
			return
		}
		explicitRef := strings.TrimSpace(r.URL.Query().Get("ref")) != ""
		targetPath := adapter.CleanCD2Path(ref)
		forceRefresh := r.URL.Query().Get("refresh") == "1"
		entries, err := cd2BE.ListDirWithOptions(r.Context(), storage.BackendRef{Path: targetPath}, forceRefresh)
		if err != nil && !explicitRef && targetPath != "/" && isCD2NotFoundError(err) {
			if rootEntries, rootErr := cd2BE.ListDirWithOptions(r.Context(), storage.BackendRef{Path: "/"}, forceRefresh); rootErr == nil {
				targetPath = "/"
				entries = rootEntries
				err = nil
			}
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "BROWSE_ERROR", err.Error())
			return
		}
		breadcrumbs, parentRef := buildCD2Breadcrumbs(targetPath)
		curName := "CloudDrive2"
		if targetPath != "/" {
			curName = path.Base(targetPath)
		}
		out := mapBrowseEntries(entries, policies, lockedRefs, false)
		writeJSON(w, http.StatusOK, map[string]any{
			"backend":       "cd2",
			"current_ref":   targetPath,
			"current_name":  curName,
			"parent_ref":    parentRef,
			"breadcrumbs":   breadcrumbs,
			"quick_roots":   quickRoots,
			"entries":       out,
			"force_refresh": forceRefresh,
		})
		return
	}

	if backend != "local" {
		writeErr(w, http.StatusBadRequest, "UNSUPPORTED_BACKEND", "仅支持 local、p115 或 cd2")
		return
	}
	s.mu.RLock()
	localBE := s.localBE
	s.mu.RUnlock()
	validated, err := localBE.ValidatePath(ref)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PATH_SANDBOX_REJECTED", err.Error())
		return
	}
	entries, err := localBE.ListDir(r.Context(), storage.BackendRef{Path: validated})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "BROWSE_ERROR", err.Error())
		return
	}
	breadcrumbs, parentRef := buildLocalBreadcrumbs(validated, s.loadAppSettings().LocalMediaRoot, localBE)
	out := mapBrowseEntries(entries, policies, lockedRefs, false)
	writeJSON(w, http.StatusOK, map[string]any{
		"backend":      "local",
		"current_ref":  validated,
		"current_name": filepath.Base(validated),
		"parent_ref":   parentRef,
		"breadcrumbs":  breadcrumbs,
		"quick_roots":  quickRoots,
		"entries":      out,
	})
}

func mapBrowseEntries(entries []adapter.Entry, policies map[string]string, locked map[string]bool, is115 bool) []BrowseEntry {
	out := make([]BrowseEntry, 0, len(entries))
	for _, e := range entries {
		ref := e.BackendRef.Path
		parentRef := filepath.Dir(e.BackendRef.Path)
		if is115 {
			ref = e.BackendRef.FID
			parentRef = e.BackendRef.ParentCID
		} else if e.BackendRef.ParentCID != "" && strings.HasPrefix(e.StableKey, "cd2:") {
			parentRef = e.BackendRef.ParentCID
		}
		pol := ""
		if e.Kind == "dir" && len(policies) > 0 {
			for _, k := range []string{e.StableKey, ref, "p115:" + ref} {
				if v, ok := policies[k]; ok {
					pol = v
					break
				}
			}
		}
		isLocked := locked[e.BackendRef.FID] || locked[e.BackendRef.Path]
		out = append(out, BrowseEntry{
			StableKey:    e.StableKey,
			Name:         e.Name,
			Kind:         e.Kind,
			Ref:          ref,
			ParentRef:    parentRef,
			RelPath:      e.Name,
			Size:         e.Size,
			Mtime:        e.Mtime,
			SHA1:         e.SHA1,
			FolderPolicy: pol,
			Locked:       isLocked,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == "dir"
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func buildLocalBreadcrumbs(current, mediaRoot string, lb *adapter.LocalBackend) ([]BrowseBreadcrumb, string) {
	rootClean := filepath.Clean(mediaRoot)
	if abs, err := filepath.Abs(rootClean); err == nil {
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			rootClean = filepath.Clean(real)
		} else {
			rootClean = filepath.Clean(abs)
		}
	}
	curClean := filepath.Clean(current)
	rel, err := filepath.Rel(rootClean, curClean)
	if err != nil || strings.HasPrefix(rel, "..") {
		parent := filepath.Dir(curClean)
		if parent == curClean || (lb != nil && func() bool { _, e := lb.ValidatePath(parent); return e != nil }()) {
			parent = ""
		}
		return []BrowseBreadcrumb{{Name: filepath.Base(curClean), Ref: curClean}}, parent
	}
	bc := []BrowseBreadcrumb{{Name: filepath.Base(rootClean), Ref: rootClean}}
	if rel != "." && rel != "" {
		parts := strings.Split(filepath.ToSlash(rel), "/")
		acc := rootClean
		for _, seg := range parts {
			if seg == "" || seg == "." {
				continue
			}
			acc = filepath.Join(acc, seg)
			bc = append(bc, BrowseBreadcrumb{Name: seg, Ref: acc})
		}
	}
	parent := ""
	if len(bc) >= 2 {
		parent = bc[len(bc)-2].Ref
	}
	return bc, parent
}

func buildCD2Breadcrumbs(targetPath string) ([]BrowseBreadcrumb, string) {
	clean := adapter.CleanCD2Path(targetPath)
	bc := []BrowseBreadcrumb{{Name: "CloudDrive2", Ref: "/"}}
	if clean != "/" {
		parts := strings.Split(strings.Trim(clean, "/"), "/")
		acc := ""
		for _, seg := range parts {
			if seg == "" {
				continue
			}
			acc += "/" + seg
			bc = append(bc, BrowseBreadcrumb{Name: seg, Ref: acc})
		}
	}
	parent := ""
	if len(bc) >= 2 {
		parent = bc[len(bc)-2].Ref
	}
	return bc, parent
}

func (s *Server) previewCacheKey(backend, rootRef string) string {
	return backend + "|" + strings.TrimSpace(rootRef)
}

func (s *Server) getOrScanPreviewSnapshot(ctx context.Context, backend, rootRef string, rescan bool, maxDirs, maxItems int) (storage.Snapshot, bool, time.Time, error) {
	key := s.previewCacheKey(backend, rootRef)
	if !rescan {
		s.previewMu.RLock()
		c, ok := s.previewSnaps[key]
		s.previewMu.RUnlock()
		if ok && time.Since(c.ScannedAt) < 15*time.Minute {
			return c.Snap, true, c.ScannedAt, nil
		}
	}
	be, err := s.backendFor(backend)
	if err != nil {
		return storage.Snapshot{}, false, time.Time{}, err
	}
	rs, _, err := s.currentRuleSet()
	if err != nil {
		return storage.Snapshot{}, false, time.Time{}, err
	}
	if maxDirs <= 0 {
		maxDirs = 80
	}
	if maxItems <= 0 {
		maxItems = 1500
	}
	locked := s.activeLockedRefs(ctx, backend)
	_, snap, err := s.scanner.ScanInMemory(ctx, be, rs, scanner.StartOptions{
		RootRef:       rootRef,
		TimeBudgetSec: 45,
		MaxDirs:       maxDirs,
		MaxItems:      maxItems,
		LockedDirRefs: locked,
	})
	if err != nil {
		return storage.Snapshot{}, false, time.Time{}, err
	}
	now := time.Now()
	s.previewMu.Lock()
	if s.previewSnaps == nil {
		s.previewSnaps = make(map[string]cachedPreviewSnap)
	}
	if len(s.previewSnaps) >= 16 {
		// Evict oldest entry
		oldestK := ""
		var oldestT time.Time
		for k, v := range s.previewSnaps {
			if oldestK == "" || v.ScannedAt.Before(oldestT) {
				oldestK = k
				oldestT = v.ScannedAt
			}
		}
		delete(s.previewSnaps, oldestK)
	}
	s.previewSnaps[key] = cachedPreviewSnap{Snap: snap, ScannedAt: now}
	s.previewMu.Unlock()
	return snap, false, now, nil
}

// handleWorkbenchPreview performs pure in-memory live preview with target aggregation tree.
func (s *Server) handleWorkbenchPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Backend     string                 `json:"backend"`
		RootRef     string                 `json:"root_ref"`
		LibraryRoot string                 `json:"library_root"`
		Rescan      bool                   `json:"rescan"`
		MaxDirs     int                    `json:"max_dirs"`
		MaxItems    int                    `json:"max_items"`
		Overrides   []storage.PlanOverride `json:"overrides"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if body.Backend == "" {
		body.Backend = "local"
	}
	body.RootRef = strings.TrimSpace(body.RootRef)
	if body.RootRef == "" {
		writeErr(w, http.StatusBadRequest, "ROOT_REF_REQUIRED", "root_ref 不能为空")
		return
	}

	snap, cached, scannedAt, err := s.getOrScanPreviewSnapshot(r.Context(), body.Backend, body.RootRef, body.Rescan, body.MaxDirs, body.MaxItems)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PREVIEW_SCAN_ERROR", err.Error())
		return
	}
	built, autoSafe, autoReason, err := s.buildLivePlan(r.Context(), snap, body.LibraryRoot, body.Overrides)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PREVIEW_BUILD_ERROR", err.Error())
		return
	}
	// Persist preview snapshot & draft plan so user can resume from「记录 → 草稿」even after leaving.
	if len(built.Plan.Operations) > 0 {
		_ = s.store.SaveSnapshot(snap)
		_ = s.store.SavePlan(built.Plan)
	}
	tree := buildTargetTree(built.Decisions, built.Plan.Conflicts)
	policies, _ := s.store.ListFolderPolicies(body.Backend)
	suggestedTargets := s.collectSuggestedTargets()

	writeJSON(w, http.StatusOK, map[string]any{
		"cached":            cached,
		"scanned_at":        id.FormatUTC(scannedAt),
		"root_ref":          body.RootRef,
		"library_root":      built.Plan.LibraryRoot,
		"item_count":        snap.ItemCount,
		"complete":          snap.Complete,
		"plan_id":           built.Plan.ID,
		"plan":              built.Plan,
		"decisions":         built.Decisions,
		"target_tree":       tree,
		"suggested_targets": suggestedTargets,
		"auto_safe":         autoSafe,
		"auto_safe_reason":  autoReason,
		"folder_policies":   policies,
	})
}

// handleWorkbenchExecute materializes an in-memory live preview into a persisted Plan, approves it, and executes in-place.
func (s *Server) handleWorkbenchExecute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Backend            string                 `json:"backend"`
		RootRef            string                 `json:"root_ref"`
		LibraryRoot        string                 `json:"library_root"`
		ContentHash        string                 `json:"content_hash"`
		ConfirmDestructive []string               `json:"confirm_destructive"`
		ConfirmLargeBatch  bool                   `json:"confirm_large_batch"`
		Overrides          []storage.PlanOverride `json:"overrides"`
		LoomTaskID         int64                  `json:"loom_task_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if body.Backend == "" {
		body.Backend = "local"
	}
	snap, _, _, err := s.getOrScanPreviewSnapshot(r.Context(), body.Backend, body.RootRef, false, 0, 0)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PREVIEW_SCAN_ERROR", err.Error())
		return
	}
	built, _, _, err := s.buildLivePlan(r.Context(), snap, body.LibraryRoot, body.Overrides)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PREVIEW_BUILD_ERROR", err.Error())
		return
	}
	plan := built.Plan
	if strings.TrimSpace(body.ContentHash) != plan.ContentHash {
		writeErr(w, http.StatusConflict, "CONTENT_HASH_MISMATCH", "实时预览已发生变化，请刷新预览后重新执行")
		return
	}
	if plan.Stats.BlockingConflicts > 0 {
		writeErr(w, http.StatusConflict, "BLOCKING_CONFLICTS", fmt.Sprintf("存在 %d 项阻塞性冲突，请先处理冲突", plan.Stats.BlockingConflicts))
		return
	}
	if len(plan.Operations) == 0 {
		writeErr(w, http.StatusBadRequest, "NO_OPERATIONS", "当前目录没有需要执行的整理操作")
		return
	}

	confirmed := map[string]bool{}
	for _, c := range body.ConfirmDestructive {
		confirmed[c] = true
	}
	var needed []string
	if plan.Stats.TrashCount > 0 && !confirmed["trash"] {
		needed = append(needed, "trash")
	}
	if plan.Stats.QuarantineCount > 0 && !confirmed["quarantine"] {
		needed = append(needed, "quarantine")
	}
	if plan.Stats.MergeCount > 0 && !confirmed["merge_into"] {
		needed = append(needed, "merge_into")
	}
	if plan.Stats.RmdirEmptyCount > 0 && !confirmed["rmdir_empty"] {
		needed = append(needed, "rmdir_empty")
	}
	if len(needed) > 0 {
		writeErr(w, http.StatusPreconditionRequired, "DESTRUCTIVE_CONFIRM_REQUIRED", "请显式确认破坏性操作类别: "+strings.Join(needed, ", "))
		return
	}
	if (len(plan.Operations) > 500 || plan.Stats.TrashCount > 50) && !body.ConfirmLargeBatch {
		writeErr(w, http.StatusPreconditionRequired, "LARGE_BATCH_CONFIRM_REQUIRED", fmt.Sprintf("本次计划包含 %d 项操作（移入回收区 %d 项），请勾选大批量确认", len(plan.Operations), plan.Stats.TrashCount))
		return
	}

	be, err := s.backendFor(plan.Backend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "后端未就绪")
		return
	}

	// Persist snapshot if not already saved during preview
	if _, exists, _ := s.store.GetSnapshot(snap.ID, false); !exists {
		if err := s.store.SaveSnapshot(snap); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
	}
	plan.Status = "approved"
	plan.ApprovedBy = "workbench"
	plan.ApprovedAt = id.NowUTC()
	if err := s.store.SavePlan(plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	s.logEvent("info", "workbench", fmt.Sprintf("工作台原地审批并启动计划 %s (%d 项操作)", plan.ID, len(plan.Operations)))

	// Invalidate cached preview snapshot since directory contents are about to change
	s.previewMu.Lock()
	delete(s.previewSnaps, s.previewCacheKey(body.Backend, body.RootRef))
	s.previewMu.Unlock()

	if r.URL.Query().Get("sync") == "1" {
		run, err := s.exec.Execute(r.Context(), plan, be)
		if err != nil {
			writeErr(w, http.StatusConflict, "EXECUTE_FAILED", err.Error())
			return
		}
		if body.LoomTaskID > 0 && run.Status == "completed" && run.Counters.Failed == 0 {
			s.markLoomTaskSorted(body.LoomTaskID, plan.ID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan": plan, "run": run})
		return
	}

	go func() {
		run, err := s.exec.Execute(context.Background(), plan, be)
		if body.LoomTaskID > 0 && err == nil && run.Status == "completed" && run.Counters.Failed == 0 {
			s.markLoomTaskSorted(body.LoomTaskID, plan.ID)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "plan": plan})
}

func (s *Server) buildLivePlan(ctx context.Context, snap storage.Snapshot, libraryRoot string, overrides []storage.PlanOverride) (planner.BuildResult, bool, string, error) {
	rs, ruleRec, err := s.currentRuleSet()
	if err != nil {
		return planner.BuildResult{}, false, "", err
	}
	libRoot := strings.TrimSpace(libraryRoot)
	if libRoot == "" {
		libRoot, _ = s.effectiveLibraryRoot(snap.Backend)
	}
	pinned, colls := extractOverrideFlags(overrides)
	libIdx, _ := s.store.FindLibraryDuplicates(snap.Backend, libRoot)
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{
		LibraryIndex:   libIdx,
		LockedDirRefs:  s.activeLockedRefs(ctx, snap.Backend),
		PinnedKeys:     pinned,
		CollectionKeys: colls,
		FolderPolicies: s.folderPolicyMap(snap.Backend),
	})
	built := planner.BuildPlan(planner.BuildInput{
		LibraryRoot:    libRoot,
		Snapshot:       snap,
		RuleSet:        rs,
		RuleSetVersion: ruleRec.Version,
		Analysis:       analysis,
		Overrides:      overrides,
	})
	built = s.preflightPlanTargets(ctx, built)
	autoSafe, autoReason := planner.CanAutoExecute(built.Plan, built.Decisions, rs)
	return built, autoSafe, autoReason, nil
}

func (s *Server) collectSuggestedTargets() []string {
	rs, _, err := s.currentRuleSet()
	if err != nil || rs == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range rs.Rules {
		t := strings.TrimSpace(r.Action.Target)
		if t == "" || strings.Contains(t, "{") {
			continue
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func buildTargetTree(decisions []planner.DecisionDetail, conflicts []storage.PlanConflict) []TargetTreeNode {
	conflictByUnit := map[string]int{}
	for _, c := range conflicts {
		if c.UnitID != "" {
			conflictByUnit[c.UnitID]++
		}
	}
	groups := map[string]*TargetTreeNode{}
	for _, d := range decisions {
		target := strings.Trim(strings.ReplaceAll(strings.TrimSpace(d.Decision.Target), "\\", "/"), "/")
		switch d.Decision.Action {
		case "trash":
			target = ".sorter-trash"
		case "quarantine":
			if target == "" {
				target = ".sorter-quarantine"
			}
		case "skip":
			if d.Facts.FolderPolicy == storage.FolderPolicyStaging {
				target = "[暂存 STAGING]"
			} else if d.Facts.Locked {
				target = "[Loom 锁定跳过]"
			} else {
				target = "[保留原位]"
			}
		case "rmdir_empty":
			target = "[清理空目录]"
		default:
			if target == "" {
				target = path.Dir(strings.ReplaceAll(d.Facts.RelPath, "\\", "/"))
				if target == "." || target == "" {
					target = "[根目录]"
				}
			}
		}
		node, ok := groups[target]
		if !ok {
			node = &TargetTreeNode{
				TargetDir: target,
				Actions:   map[string]int{},
			}
			groups[target] = node
		}
		node.Count++
		node.TotalBytes += d.Facts.Size
		node.Actions[d.Decision.Action]++
		if d.Decision.ReviewRequired {
			node.ReviewCount++
		}
		node.ConflictCount += conflictByUnit[d.Facts.UnitID]
		node.Items = append(node.Items, TargetTreeItem{
			UnitID:         d.Facts.UnitID,
			StableKey:      d.Facts.StableKey,
			Kind:           d.Facts.Kind,
			RelPath:        d.Facts.RelPath,
			NameBefore:     d.Decision.NameBefore,
			NameAfter:      d.Decision.NameAfter,
			Size:           d.Facts.Size,
			Action:         d.Decision.Action,
			Tier:           d.Decision.Tier,
			RuleID:         d.Decision.RuleID,
			FolderPolicy:   d.Facts.FolderPolicy,
			BundleKind:     d.Facts.BundleKind,
			ReviewRequired: d.Decision.ReviewRequired,
			Locked:         d.Facts.Locked,
			Override:       d.Override,
		})
	}
	out := make([]TargetTreeNode, 0, len(groups))
	for _, n := range groups {
		out = append(out, *n)
	}
	sort.Slice(out, func(i, j int) bool {
		// Put special bracketed/hidden buckets after normal target directories
		iSpec := strings.HasPrefix(out[i].TargetDir, "[") || strings.HasPrefix(out[i].TargetDir, ".")
		jSpec := strings.HasPrefix(out[j].TargetDir, "[") || strings.HasPrefix(out[j].TargetDir, ".")
		if iSpec != jSpec {
			return !iSpec
		}
		return out[i].TargetDir < out[j].TargetDir
	})
	return out
}
