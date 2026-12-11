package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/loombridge"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// LoomLinkConfig persists the direct HTTP bidirectional link between Loom and Loom Sorter.
type LoomLinkConfig struct {
	Enabled           bool   `json:"enabled"`
	LoomURL           string `json:"loom_url"`
	SelfURL           string `json:"self_url,omitempty"`
	SecretSealed      string `json:"secret_sealed,omitempty"`
	OnNotifyMode      string `json:"on_notify_mode"`     // queue_only (default) | auto_preview | auto_safe
	AllowAutoExecute  bool   `json:"allow_auto_execute"` // Explicit local opt-in required before auto_safe executes
	CloudRootCID      string `json:"cloud_root_cid,omitempty"`
	CloudRootName     string `json:"cloud_root_name,omitempty"`
	ExtractOutputCID  string `json:"extract_output_cid,omitempty"`
	ExtractOutputName string `json:"extract_output_name,omitempty"`
	OfflineCID        string `json:"offline_cid,omitempty"`
	OfflineName       string `json:"offline_name,omitempty"`
	LastPairedAt      string `json:"last_paired_at,omitempty"`
	LastNotifyAt      string `json:"last_notify_at,omitempty"`
}

func normalizeHTTPURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", nil
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("无效的服务地址，请输入例如 http://192.168.1.10:5656")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func normalizeNotifyMode(m string) string {
	switch strings.TrimSpace(m) {
	case "auto_preview", "auto_safe":
		return strings.TrimSpace(m)
	default:
		return "queue_only"
	}
}

func (s *Server) loadLoomLinkConfig() LoomLinkConfig {
	cfg := LoomLinkConfig{
		OnNotifyMode: "queue_only",
	}
	_, _ = s.store.GetJSON("loom_link_config", &cfg)
	cfg.OnNotifyMode = normalizeNotifyMode(cfg.OnNotifyMode)
	return cfg
}

func (s *Server) saveLoomLinkConfig(cfg LoomLinkConfig) error {
	cfg.OnNotifyMode = normalizeNotifyMode(cfg.OnNotifyMode)
	return s.store.SetJSON("loom_link_config", cfg)
}

func (s *Server) linkSecret(cfg LoomLinkConfig) string {
	if cfg.SecretSealed == "" {
		return ""
	}
	plain, err := s.store.Unseal(cfg.SecretSealed)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(plain)
}

func (s *Server) verifyIncomingLinkSecret(r *http.Request) bool {
	cfg := s.loadLoomLinkConfig()
	expected := s.linkSecret(cfg)
	if expected == "" {
		// Fail-closed: require a configured pairing secret.
		return false
	}
	got := strings.TrimSpace(r.Header.Get("X-Link-Secret"))
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func (s *Server) loadLinkedLoomTasks() []loombridge.LoomTask {
	var list []loombridge.LoomTask
	_, _ = s.store.GetJSON("linked_loom_tasks", &list)
	return list
}

func (s *Server) upsertLinkedLoomTasks(incoming ...loombridge.LoomTask) {
	if len(incoming) == 0 {
		return
	}
	existing := s.loadLinkedLoomTasks()
	byID := make(map[int64]loombridge.LoomTask, len(existing)+len(incoming))
	for _, t := range existing {
		byID[t.ID] = t
	}
	for _, t := range incoming {
		if t.ID == 0 {
			continue
		}
		if t.ResolvedBackend == "" && strings.TrimSpace(t.TargetCID) != "" && t.TargetCID != "0" {
			t.ResolvedBackend = "p115"
			t.ResolvedRef = t.TargetCID
		}
		byID[t.ID] = t
	}
	merged := make([]loombridge.LoomTask, 0, len(byID))
	for _, t := range byID {
		merged = append(merged, t)
	}
	sort.Slice(merged, func(i, j int) bool {
		return merged[i].ID > merged[j].ID
	})
	if len(merged) > 200 {
		merged = merged[:200]
	}
	_ = s.store.SetJSON("linked_loom_tasks", merged)
}

func (s *Server) effectiveLoomMeta(br loombridge.State, link LoomLinkConfig) loombridge.State {
	if br.Available {
		return br
	}
	if link.Enabled && strings.TrimSpace(link.LoomURL) != "" {
		return loombridge.State{
			CloudRootCID:      link.CloudRootCID,
			CloudRootName:     link.CloudRootName,
			ExtractOutputCID:  link.ExtractOutputCID,
			ExtractOutputName: link.ExtractOutputName,
			OfflineCID:        link.OfflineCID,
			OfflineName:       link.OfflineName,
		}
	}
	return br
}

func (s *Server) mergedLoomTasks(br loombridge.State) []loombridge.LoomTask {
	linked := s.loadLinkedLoomTasks()
	if len(linked) == 0 {
		return br.AllTasks
	}
	byID := make(map[int64]loombridge.LoomTask, len(br.AllTasks)+len(linked))
	for _, t := range linked {
		byID[t.ID] = t
	}
	for _, t := range br.AllTasks {
		// Prefer loom.db row if present, keeping any resolved fields
		byID[t.ID] = t
	}
	out := make([]loombridge.LoomTask, 0, len(byID))
	for _, t := range byID {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID > out[j].ID
	})
	return out
}

// handleGetLink returns the current Loom direct-link settings (without echoing secret).
func (s *Server) handleGetLink(w http.ResponseWriter, _ *http.Request) {
	cfg := s.loadLoomLinkConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":             cfg.Enabled,
		"loom_url":            cfg.LoomURL,
		"self_url":            cfg.SelfURL,
		"has_secret":          cfg.SecretSealed != "",
		"on_notify_mode":      cfg.OnNotifyMode,
		"allow_auto_execute":  cfg.AllowAutoExecute,
		"cloud_root_cid":      cfg.CloudRootCID,
		"cloud_root_name":     cfg.CloudRootName,
		"extract_output_cid":  cfg.ExtractOutputCID,
		"extract_output_name": cfg.ExtractOutputName,
		"offline_cid":         cfg.OfflineCID,
		"offline_name":        cfg.OfflineName,
		"last_paired_at":      cfg.LastPairedAt,
		"last_notify_at":      cfg.LastNotifyAt,
	})
}

// handleSaveLink saves Loom direct-link configuration.
func (s *Server) handleSaveLink(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled          *bool  `json:"enabled"`
		LoomURL          string `json:"loom_url"`
		SelfURL          string `json:"self_url"`
		Secret           string `json:"secret"`
		ClearSecret      bool   `json:"clear_secret"`
		OnNotifyMode     string `json:"on_notify_mode"`
		AllowAutoExecute *bool  `json:"allow_auto_execute"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	cur := s.loadLoomLinkConfig()
	if body.Enabled != nil {
		cur.Enabled = *body.Enabled
	}
	if strings.TrimSpace(body.LoomURL) != "" || body.Enabled != nil {
		u, err := normalizeHTTPURL(body.LoomURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_URL", err.Error())
			return
		}
		cur.LoomURL = u
	}
	if strings.TrimSpace(body.SelfURL) != "" {
		u, err := normalizeHTTPURL(body.SelfURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_SELF_URL", err.Error())
			return
		}
		cur.SelfURL = u
	}
	if body.OnNotifyMode != "" {
		cur.OnNotifyMode = normalizeNotifyMode(body.OnNotifyMode)
	}
	if body.AllowAutoExecute != nil {
		cur.AllowAutoExecute = *body.AllowAutoExecute
	}
	if body.ClearSecret {
		cur.SecretSealed = ""
	} else if strings.TrimSpace(body.Secret) != "" {
		if sealed, err := s.store.Seal(strings.TrimSpace(body.Secret)); err == nil {
			cur.SecretSealed = sealed
		}
	}
	if err := s.saveLoomLinkConfig(cur); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	s.handleGetLink(w, r)
}

func inferRequestOrigin(r *http.Request) string {
	if orig := strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/"); orig != "" {
		return orig
	}
	if host := strings.TrimSpace(r.Host); host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + host
	}
	return ""
}

// handlePairWithLoom initiates 1-click bidirectional pairing from Sorter -> Loom.
func (s *Server) handlePairWithLoom(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LoomURL          string `json:"loom_url"`
		SelfURL          string `json:"self_url"`
		Secret           string `json:"secret"`
		OnNotifyMode     string `json:"on_notify_mode"`
		AllowAutoExecute *bool  `json:"allow_auto_execute"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body)

	cur := s.loadLoomLinkConfig()
	loomURL := strings.TrimSpace(body.LoomURL)
	if loomURL == "" {
		loomURL = cur.LoomURL
	}
	loomURL, err := normalizeHTTPURL(loomURL)
	if err != nil || loomURL == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "请先填写 Loom 的访问地址（例如 http://192.168.1.10:5656）"})
		return
	}

	selfURL := strings.TrimSpace(body.SelfURL)
	if selfURL == "" {
		selfURL = cur.SelfURL
	}
	if selfURL == "" {
		selfURL = inferRequestOrigin(r)
	}
	selfURL, _ = normalizeHTTPURL(selfURL)

	secret := strings.TrimSpace(body.Secret)
	if secret == "" {
		secret = s.linkSecret(cur)
	}
	if secret == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "请填写配对码（需与 Loom 端保持一致）"})
		return
	}

	// Call Loom's handshake endpoint
	payload, _ := json.Marshal(map[string]any{
		"sorter_url": selfURL,
		"secret":     secret,
		"version":    s.cfg.Version,
	})
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, loomURL+"/api/v1/link/handshake", bytes.NewReader(payload))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Link-Secret", secret)
	}
	cli := &http.Client{Timeout: 8 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "无法连接到 Loom：" + err.Error()})
		return
	}
	defer resp.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": fmt.Sprintf("Loom 拒绝配对 (HTTP %d)：%s", resp.StatusCode, strings.TrimSpace(string(rawResp)))})
		return
	}

	var hs struct {
		OK                bool   `json:"ok"`
		Service           string `json:"service"`
		Version           string `json:"version"`
		CloudRootCID      string `json:"cloud_root_cid"`
		CloudRootName     string `json:"cloud_root_name"`
		ExtractOutputCID  string `json:"extract_output_cid"`
		ExtractOutputName string `json:"extract_output_name"`
		OfflineCID        string `json:"offline_cid"`
		OfflineName       string `json:"offline_name"`
		Error             string `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &hs); err != nil || !hs.OK {
		msg := hs.Error
		if msg == "" {
			msg = "目标地址不是有效的 Loom 服务"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg})
		return
	}

	cur.Enabled = true
	cur.LoomURL = loomURL
	cur.SelfURL = selfURL
	if body.OnNotifyMode != "" {
		cur.OnNotifyMode = normalizeNotifyMode(body.OnNotifyMode)
	}
	if body.AllowAutoExecute != nil {
		cur.AllowAutoExecute = *body.AllowAutoExecute
	}
	if secret != "" {
		if sealed, err := s.store.Seal(secret); err == nil {
			cur.SecretSealed = sealed
		}
	}
	cur.CloudRootCID = hs.CloudRootCID
	cur.CloudRootName = hs.CloudRootName
	cur.ExtractOutputCID = hs.ExtractOutputCID
	cur.ExtractOutputName = hs.ExtractOutputName
	cur.OfflineCID = hs.OfflineCID
	cur.OfflineName = hs.OfflineName
	cur.LastPairedAt = id.NowUTC()
	_ = s.saveLoomLinkConfig(cur)

	// Immediately sync Loom tasks over HTTP
	pulled := s.pullTasksFromLoomHTTP(r.Context(), cur)
	s.logEvent("info", "link", fmt.Sprintf("已与 Loom (%s) 完成双向配对，同步 %d 条任务", loomURL, pulled))
	s.bus.Publish("loom.bridge", map[string]any{"available": true, "paired": true, "loom_url": loomURL})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"loom_url":            loomURL,
		"loom_version":        hs.Version,
		"cloud_root_name":     hs.CloudRootName,
		"extract_output_name": hs.ExtractOutputName,
		"synced_tasks":        pulled,
	})
}

// handleLinkHandshake accepts pairing initiated by Loom -> Sorter and saves Loom's coordinates automatically.
func (s *Server) handleLinkHandshake(w http.ResponseWriter, r *http.Request) {
	if !s.verifyIncomingLinkSecret(r) {
		writeErr(w, http.StatusUnauthorized, "INVALID_LINK_SECRET", "配对码不匹配")
		return
	}
	var body struct {
		LoomURL           string `json:"loom_url"`
		Secret            string `json:"secret"`
		CloudRootCID      string `json:"cloud_root_cid"`
		CloudRootName     string `json:"cloud_root_name"`
		ExtractOutputCID  string `json:"extract_output_cid"`
		ExtractOutputName string `json:"extract_output_name"`
		OfflineCID        string `json:"offline_cid"`
		OfflineName       string `json:"offline_name"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body)

	cur := s.loadLoomLinkConfig()
	if u, err := normalizeHTTPURL(body.LoomURL); err == nil && u != "" {
		cur.Enabled = true
		cur.LoomURL = u
		if cur.SelfURL == "" {
			cur.SelfURL = inferRequestOrigin(r)
		}
		if strings.TrimSpace(body.Secret) != "" && cur.SecretSealed == "" {
			if sealed, err := s.store.Seal(strings.TrimSpace(body.Secret)); err == nil {
				cur.SecretSealed = sealed
			}
		}
		if body.CloudRootCID != "" {
			cur.CloudRootCID = body.CloudRootCID
		}
		if body.CloudRootName != "" {
			cur.CloudRootName = body.CloudRootName
		}
		if body.ExtractOutputCID != "" {
			cur.ExtractOutputCID = body.ExtractOutputCID
		}
		if body.ExtractOutputName != "" {
			cur.ExtractOutputName = body.ExtractOutputName
		}
		if body.OfflineCID != "" {
			cur.OfflineCID = body.OfflineCID
		}
		if body.OfflineName != "" {
			cur.OfflineName = body.OfflineName
		}
		cur.LastPairedAt = id.NowUTC()
		_ = s.saveLoomLinkConfig(cur)
		go func(cfg LoomLinkConfig) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			_ = s.pullTasksFromLoomHTTP(ctx, cfg)
			s.bus.Publish("loom.bridge", map[string]any{"available": true, "paired": true, "loom_url": cfg.LoomURL})
		}(cur)
		s.logEvent("info", "link", fmt.Sprintf("已接受来自 Loom (%s) 的双向配对", u))
	}

	s.mu.RLock()
	cd2Connected := s.cd2BE != nil
	s.mu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"service":        "loom-sorter",
		"version":        s.cfg.Version,
		"cd2_connected":  cd2Connected,
		"on_notify_mode": cur.OnNotifyMode,
	})
}

// handleLinkNotify receives instant real-time task completion commands from Loom.
func (s *Server) handleLinkNotify(w http.ResponseWriter, r *http.Request) {
	if !s.verifyIncomingLinkSecret(r) {
		writeErr(w, http.StatusUnauthorized, "INVALID_LINK_SECRET", "配对码校验失败")
		return
	}
	var body struct {
		Event             string `json:"event"` // task_done
		TaskID            int64  `json:"task_id"`
		Kind              string `json:"kind"`
		Title             string `json:"title"`
		Status            string `json:"status"`
		Stage             string `json:"stage"`
		Detail            string `json:"detail"`
		TargetCID         string `json:"target_cid"`
		OutputName        string `json:"output_name"`
		CloudRootName     string `json:"cloud_root_name"`
		ExtractOutputName string `json:"extract_output_name"`
		OfflineName       string `json:"offline_name"`
		CreatedAt         int64  `json:"created_at"`
		UpdatedAt         int64  `json:"updated_at"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	cfg := s.loadLoomLinkConfig()
	if !cfg.Enabled {
		writeErr(w, http.StatusConflict, "LINK_DISABLED", "Loom 联动未启用")
		return
	}
	if body.Event != "" && body.Event != "task_done" {
		writeErr(w, http.StatusBadRequest, "INVALID_EVENT", "仅支持 task_done 事件")
		return
	}
	if body.TaskID <= 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_TASK_ID", "task_id 必须大于 0")
		return
	}
	if body.Status != "" && body.Status != "done" {
		writeErr(w, http.StatusBadRequest, "INVALID_STATUS", "仅接受 status=done 的完成通知")
		return
	}

	nowUnix := time.Now().Unix()
	if body.UpdatedAt == 0 {
		body.UpdatedAt = nowUnix
	}
	if body.CreatedAt == 0 {
		body.CreatedAt = nowUnix
	}
	if body.Status == "" {
		body.Status = "done"
	}
	if body.Kind == "" {
		body.Kind = "extract"
	}

	// Idempotent dedup by task_id + updated_at to prevent duplicate auto-sort triggers.
	dedupKey := fmt.Sprintf("%d:%d", body.TaskID, body.UpdatedAt)
	var seenMap map[string]int64
	_, _ = s.store.GetJSON("link_notify_dedup", &seenMap)
	if seenMap == nil {
		seenMap = map[string]int64{}
	}
	isDup := seenMap[dedupKey] > 0
	if !isDup {
		seenMap[dedupKey] = nowUnix
		if len(seenMap) > 500 {
			for k, ts := range seenMap {
				if nowUnix-ts > 7*86400 {
					delete(seenMap, k)
				}
			}
		}
		_ = s.store.SetJSON("link_notify_dedup", seenMap)
	}

	if body.CloudRootName != "" {
		cfg.CloudRootName = body.CloudRootName
	}
	if body.ExtractOutputName != "" {
		cfg.ExtractOutputName = body.ExtractOutputName
	}
	if body.OfflineName != "" {
		cfg.OfflineName = body.OfflineName
	}
	cfg.LastNotifyAt = id.NowUTC()
	_ = s.saveLoomLinkConfig(cfg)

	task := loombridge.LoomTask{
		ID:              body.TaskID,
		Kind:            body.Kind,
		Title:           body.Title,
		Status:          body.Status,
		Stage:           body.Stage,
		Detail:          body.Detail,
		TargetCID:       strings.TrimSpace(body.TargetCID),
		CreatedAt:       body.CreatedAt,
		UpdatedAt:       body.UpdatedAt,
		ResolvedBackend: "p115",
		ResolvedRef:     strings.TrimSpace(body.TargetCID),
		ResolvedLabel:   strings.TrimSpace(body.OutputName),
	}
	if task.ResolvedLabel == "" && task.TargetCID != "" {
		task.ResolvedLabel = "115 云端目录"
	}
	s.upsertLinkedLoomTasks(task)
	if s.bridge != nil {
		_, _ = s.bridge.SyncIfChanged(r.Context())
	}

	s.logEvent("info", "link", fmt.Sprintf("收到 Loom 完成通知：%s（处理策略：%s）", task.Title, cfg.OnNotifyMode))
	s.bus.Publish("loom.bridge", map[string]any{
		"event":   "task_done",
		"task_id": task.ID,
		"title":   task.Title,
		"mode":    cfg.OnNotifyMode,
	})

	// Respect user's anti-risk policy: queue_only does ZERO cloud scanning!
	if !isDup && (cfg.OnNotifyMode == "auto_preview" || cfg.OnNotifyMode == "auto_safe") {
		go s.handleAutoSortForLinkedTask(task, cfg.OnNotifyMode)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"accepted":       true,
		"deduped":        isDup,
		"on_notify_mode": cfg.OnNotifyMode,
		"task_id":        task.ID,
	})
}

func (s *Server) handleAutoSortForLinkedTask(task loombridge.LoomTask, mode string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Pick CD2 first if connected, else p115
	s.mu.RLock()
	cd2BE := s.cd2BE
	p115BE := s.p115BE
	s.mu.RUnlock()

	targetBackend := ""
	targetRef := ""
	if cd2BE != nil {
		cd2St := s.loadCD2Settings()
		var br loombridge.State
		if s.bridge != nil {
			br = s.bridge.State()
		}
		br = s.effectiveLoomMeta(br, s.loadLoomLinkConfig())
		if p, exact := s.resolveLoomTaskCD2Static(task, br, cd2St, s.loadCIDPathCache()); exact && p != "" {
			targetBackend = "cd2"
			targetRef = p
		}
	}
	if targetRef == "" && p115BE != nil && task.TargetCID != "" && task.TargetCID != "0" {
		targetBackend = "p115"
		targetRef = task.TargetCID
	}
	if targetBackend == "" || targetRef == "" {
		return
	}

	snap, _, _, err := s.getOrScanPreviewSnapshot(ctx, targetBackend, targetRef, true, 80, 1500)
	if err != nil {
		s.logEvent("warn", "link", fmt.Sprintf("自动预扫描任务 %s 失败: %v", task.Title, err))
		return
	}
	built, autoSafe, _, err := s.buildLivePlan(ctx, snap, "", nil)
	if err != nil || len(built.Plan.Operations) == 0 {
		return
	}
	_ = s.store.SaveSnapshot(snap)
	plan := built.Plan
	linkCfg := s.loadLoomLinkConfig()
	if mode == "auto_safe" && autoSafe && linkCfg.AllowAutoExecute {
		plan.Status = "approved"
		plan.ApprovedBy = "loom_link_auto_safe"
		plan.ApprovedAt = id.NowUTC()
		_ = s.store.SavePlan(plan)
		if be, err := s.backendFor(plan.Backend); err == nil {
			if _, err := s.exec.Execute(ctx, plan, be); err == nil {
				_ = s.saveLoomTaskState(fmt.Sprintf("%d", task.ID), loomTaskSortState{SortStatus: "sorted", LastPlanID: plan.ID})
				s.notifyLoomTaskSorted(task.ID, plan.ID)
			}
		}
		return
	}
	_ = s.store.SavePlan(plan)
	s.logEvent("info", "link", fmt.Sprintf("已为云锦任务「%s」自动生成待确认草稿 (%d 项)", task.Title, len(plan.Operations)))
}

// pullTasksFromLoomHTTP fetches recent tasks directly from Loom's /api/v1/link/tasks endpoint.
func (s *Server) pullTasksFromLoomHTTP(ctx context.Context, cfg LoomLinkConfig) int {
	if !cfg.Enabled || strings.TrimSpace(cfg.LoomURL) == "" {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.LoomURL+"/api/v1/link/tasks", nil)
	if err != nil {
		return 0
	}
	if sec := s.linkSecret(cfg); sec != "" {
		req.Header.Set("X-Link-Secret", sec)
	}
	cli := &http.Client{Timeout: 6 * time.Second}
	resp, err := cli.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			resp.Body.Close()
		}
		return 0
	}
	defer resp.Body.Close()
	var res struct {
		OK                bool                  `json:"ok"`
		CloudRootCID      string                `json:"cloud_root_cid"`
		CloudRootName     string                `json:"cloud_root_name"`
		ExtractOutputCID  string                `json:"extract_output_cid"`
		ExtractOutputName string                `json:"extract_output_name"`
		OfflineCID        string                `json:"offline_cid"`
		OfflineName       string                `json:"offline_name"`
		Items             []loombridge.LoomTask `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || !res.OK {
		return 0
	}
	if res.CloudRootName != "" || res.ExtractOutputName != "" || res.OfflineName != "" {
		cfg.CloudRootCID = res.CloudRootCID
		cfg.CloudRootName = res.CloudRootName
		cfg.ExtractOutputCID = res.ExtractOutputCID
		cfg.ExtractOutputName = res.ExtractOutputName
		cfg.OfflineCID = res.OfflineCID
		cfg.OfflineName = res.OfflineName
		_ = s.saveLoomLinkConfig(cfg)
	}
	if len(res.Items) > 0 {
		s.upsertLinkedLoomTasks(res.Items...)
	}
	return len(res.Items)
}

// notifyLoomTaskSorted tells Loom that a task has been organized by Sorter.
func (s *Server) notifyLoomTaskSorted(taskID int64, planID string) {
	if taskID <= 0 {
		return
	}
	cfg := s.loadLoomLinkConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.LoomURL) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		payload, _ := json.Marshal(map[string]any{
			"task_id":   taskID,
			"plan_id":   planID,
			"sorted_at": id.NowUTC(),
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.LoomURL+"/api/v1/link/task-sorted", bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if sec := s.linkSecret(cfg); sec != "" {
			req.Header.Set("X-Link-Secret", sec)
		}
		cli := &http.Client{Timeout: 6 * time.Second}
		resp, err := cli.Do(req)
		if err == nil && resp != nil {
			resp.Body.Close()
		}
	}()
}

// fetchLinkedLoomLocks pulls active locked CIDs from Loom over HTTP if direct link is enabled.
func (s *Server) fetchLinkedLoomLocks(ctx context.Context) []string {
	cfg := s.loadLoomLinkConfig()
	if !cfg.Enabled || strings.TrimSpace(cfg.LoomURL) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.LoomURL+"/api/v1/link/tasks", nil)
	if err != nil {
		return nil
	}
	if sec := s.linkSecret(cfg); sec != "" {
		req.Header.Set("X-Link-Secret", sec)
	}
	cli := &http.Client{Timeout: 3 * time.Second}
	resp, err := cli.Do(req)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			resp.Body.Close()
		}
		return nil
	}
	defer resp.Body.Close()
	var res struct {
		ActiveLockedCIDs []string `json:"active_locked_cids"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	return res.ActiveLockedCIDs
}

// Keep storage import referenced for SaveSnapshot / SavePlan above.
var _ = storage.PlanRecord{}
