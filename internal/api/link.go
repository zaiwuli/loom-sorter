package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/handoff"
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

// noRedirectClient builds an HTTP client that never follows redirects, so
// the X-Link-Secret header cannot leak to a redirect target host.
func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// validateLinkURLHost rejects URLs whose host is loopback/metadata or which
// embed credentials/query/fragment — the adopted loom_url must never point
// the backend at arbitrary internal services via a pairing handshake.
func validateLinkURLHost(raw string, allowLoopback bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("无效的服务地址")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("服务地址不允许包含内嵌凭据、查询或片段")
	}
	if allowLoopback {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" {
		return fmt.Errorf("不允许指向回环或云元数据地址：%s", u.Hostname())
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && (ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()) {
		return fmt.Errorf("不允许指向回环或云元数据地址：%s", u.Hostname())
	}
	return nil
}

// updateLoomLinkConfig performs load-modify-save atomically under linkCfgMu
// so concurrent handshakes/notifies cannot resurrect stale snapshots.
func (s *Server) updateLoomLinkConfig(mut func(*LoomLinkConfig)) error {
	s.linkCfgMu.Lock()
	defer s.linkCfgMu.Unlock()
	cur := s.loadLoomLinkConfig()
	mut(&cur)
	cur.OnNotifyMode = normalizeNotifyMode(cur.OnNotifyMode)
	return s.store.SetJSON("loom_link_config", cur)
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

// verifyHandshakeSecret gates the pairing handshake only. When no secret has
// been configured yet on this side, the first handshake is accepted and its
// secret adopted (handled by the caller), which makes one-click pairing work
// from either direction; once a secret exists it must match. All other link
// endpoints stay fail-closed via verifyIncomingLinkSecret.
func (s *Server) verifyHandshakeSecret(r *http.Request) bool {
	cfg := s.loadLoomLinkConfig()
	expected := s.linkSecret(cfg)
	got := strings.TrimSpace(r.Header.Get("X-Link-Secret"))
	if expected == "" {
		// Adopt-on-first-pair requires a presented secret of minimum length
		// to adopt; a bare or trivially weak secret stays rejected.
		return len(got) >= 8
	}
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
		// Expand root-aliased local refs (media:/..., work:/...) to absolute
		// paths using the stored handoff roots, same as the notify path, so
		// HTTP-only deployments can organize local extract outputs.
		if t.ResolvedBackend == "local" && (strings.HasPrefix(t.ResolvedRef, "media:/") || strings.HasPrefix(t.ResolvedRef, "work:/")) {
			hc := s.loadHandoffConfig()
			if resolved, err := handoff.ResolveLocalRef(t.ResolvedRef, hc.MediaRoot, hc.WorkDir); err == nil {
				t.ResolvedRef = resolved
			}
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
		Enabled          *bool   `json:"enabled"`
		LoomURL          *string `json:"loom_url"`
		SelfURL          string  `json:"self_url"`
		Secret           string  `json:"secret"`
		ClearSecret      bool    `json:"clear_secret"`
		OnNotifyMode     string  `json:"on_notify_mode"`
		AllowAutoExecute *bool   `json:"allow_auto_execute"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	// Pre-validate/normalize/seal outside the lock; apply atomically inside it.
	var normLoomURL, normSelfURL *string
	if body.LoomURL != nil {
		u, err := normalizeHTTPURL(*body.LoomURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_URL", err.Error())
			return
		}
		if u != "" {
			if verr := validateLinkURLHost(u, s.allowLoopbackLinks); verr != nil {
				writeErr(w, http.StatusBadRequest, "INVALID_URL", verr.Error())
				return
			}
		}
		normLoomURL = &u
	}
	if strings.TrimSpace(body.SelfURL) != "" {
		u, err := normalizeHTTPURL(body.SelfURL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_SELF_URL", err.Error())
			return
		}
		normSelfURL = &u
	}
	var sealedSecret *string
	if !body.ClearSecret && strings.TrimSpace(body.Secret) != "" {
		if sealed, err := s.store.Seal(strings.TrimSpace(body.Secret)); err == nil {
			sealedSecret = &sealed
		}
	}
	if err := s.updateLoomLinkConfig(func(cur *LoomLinkConfig) {
		if body.Enabled != nil {
			cur.Enabled = *body.Enabled
		}
		if normLoomURL != nil {
			cur.LoomURL = *normLoomURL
		}
		if normSelfURL != nil {
			cur.SelfURL = *normSelfURL
		}
		if body.OnNotifyMode != "" {
			cur.OnNotifyMode = normalizeNotifyMode(body.OnNotifyMode)
		}
		if body.AllowAutoExecute != nil {
			cur.AllowAutoExecute = *body.AllowAutoExecute
		}
		if body.ClearSecret {
			cur.SecretSealed = ""
		} else if sealedSecret != nil {
			cur.SecretSealed = *sealedSecret
		}
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	s.reloadBackends()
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
	if verr := validateLinkURLHost(loomURL, s.allowLoopbackLinks); verr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": verr.Error()})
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
	cli := noRedirectClient(8 * time.Second)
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

	var sealedSecret string
	if secret != "" {
		if sealed, serr := s.store.Seal(secret); serr == nil {
			sealedSecret = sealed
		}
	}
	pairedAt := id.NowUTC()
	if err := s.updateLoomLinkConfig(func(c *LoomLinkConfig) {
		c.Enabled = true
		c.LoomURL = loomURL
		c.SelfURL = selfURL
		if body.OnNotifyMode != "" {
			c.OnNotifyMode = normalizeNotifyMode(body.OnNotifyMode)
		}
		if body.AllowAutoExecute != nil {
			c.AllowAutoExecute = *body.AllowAutoExecute
		}
		if sealedSecret != "" {
			c.SecretSealed = sealedSecret
		}
		c.CloudRootCID = hs.CloudRootCID
		c.CloudRootName = hs.CloudRootName
		c.ExtractOutputCID = hs.ExtractOutputCID
		c.ExtractOutputName = hs.ExtractOutputName
		c.OfflineCID = hs.OfflineCID
		c.OfflineName = hs.OfflineName
		c.LastPairedAt = pairedAt
	}); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "保存配对配置失败：" + err.Error()})
		return
	}
	cur = s.loadLoomLinkConfig()
	s.reloadBackends()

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
	if !s.verifyHandshakeSecret(r) {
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
	// Only the header secret was actually verified; adopt exactly that.
	adoptSecret := strings.TrimSpace(r.Header.Get("X-Link-Secret"))

	loomURL, urlErr := normalizeHTTPURL(body.LoomURL)
	if urlErr != nil || loomURL == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_LOOM_URL", "loom_url 缺失或无效")
		return
	}
	if verr := validateLinkURLHost(loomURL, s.allowLoopbackLinks); verr != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_LOOM_URL", verr.Error())
		return
	}
	selfURL := inferRequestOrigin(r)
	pairedAt := id.NowUTC()
	saveErr := s.updateLoomLinkConfig(func(cur *LoomLinkConfig) {
		cur.Enabled = true
		cur.LoomURL = loomURL
		if cur.SelfURL == "" {
			cur.SelfURL = selfURL
		}
		if adoptSecret != "" && cur.SecretSealed == "" {
			if sealed, serr := s.store.Seal(adoptSecret); serr == nil {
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
		cur.LastPairedAt = pairedAt
	})
	if saveErr != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", "保存配对配置失败")
		return
	}
	cur := s.loadLoomLinkConfig()
	s.reloadBackends()
	go func(cfg LoomLinkConfig) {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		_ = s.pullTasksFromLoomHTTP(ctx, cfg)
		s.bus.Publish("loom.bridge", map[string]any{"available": true, "paired": true, "loom_url": cfg.LoomURL})
	}(cur)
	s.logEvent("info", "link", fmt.Sprintf("已接受来自 Loom (%s) 的双向配对", loomURL))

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
		Event        string `json:"event"` // task_done
		TaskID       int64  `json:"task_id"`
		Kind         string `json:"kind"`
		Title        string `json:"title"`
		Status       string `json:"status"`
		Stage        string `json:"stage"`
		Detail       string `json:"detail"`
		TargetCID    string `json:"target_cid"`
		OutputName   string `json:"output_name"`
		ManifestID   string `json:"manifest_id,omitempty"`
		Backend      string `json:"backend,omitempty"` // p115 (default) | local
		OutputRef    string `json:"output_ref,omitempty"`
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

	// Idempotent dedup by task_id + manifest_id (preferred) or task_id + updated_at.
	// The read-modify-write of the dedup map is mutex-guarded: Loom fires one
	// goroutine per task, and concurrent handlers previously lost entries.
	dedupKey := fmt.Sprintf("%d:%d", body.TaskID, body.UpdatedAt)
	if strings.TrimSpace(body.ManifestID) != "" {
		dedupKey = fmt.Sprintf("%d:%s", body.TaskID, strings.TrimSpace(body.ManifestID))
	}
	s.linkDedupMu.Lock()
	var seenMap map[string]int64
	_, _ = s.store.GetJSON("link_notify_dedup", &seenMap)
	if seenMap == nil {
		seenMap = map[string]int64{}
	}
	isDup := seenMap[dedupKey] > 0
	if !isDup {
		seenMap[dedupKey] = nowUnix
		if len(seenMap) > 500 {
			// Prune oldest entries down to 500 (previous age-based prune could
			// leave the map growing unbounded when entries were younger than 7d).
			type kv struct {
				k  string
				ts int64
			}
			entries := make([]kv, 0, len(seenMap))
			for k, ts := range seenMap {
				entries = append(entries, kv{k, ts})
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].ts > entries[j].ts })
			for _, e := range entries[500:] {
				delete(seenMap, e.k)
			}
		}
		_ = s.store.SetJSON("link_notify_dedup", seenMap)
	}
	s.linkDedupMu.Unlock()

	_ = s.updateLoomLinkConfig(func(cur *LoomLinkConfig) {
		if body.CloudRootName != "" {
			cur.CloudRootName = body.CloudRootName
		}
		if body.ExtractOutputName != "" {
			cur.ExtractOutputName = body.ExtractOutputName
		}
		if body.OfflineName != "" {
			cur.OfflineName = body.OfflineName
		}
		cur.LastNotifyAt = id.NowUTC()
	})

	task := loombridge.LoomTask{
		ID:         body.TaskID,
		Kind:       body.Kind,
		Title:      body.Title,
		Status:     body.Status,
		Stage:      body.Stage,
		Detail:     body.Detail,
		TargetCID:  strings.TrimSpace(body.TargetCID),
		CreatedAt:  body.CreatedAt,
		UpdatedAt:  body.UpdatedAt,
	}
	if body.Backend == "local" || strings.HasPrefix(body.OutputRef, "media:/") || strings.HasPrefix(body.OutputRef, "work:/") {
		task.ResolvedBackend = "local"
		task.ResolvedRef = strings.TrimSpace(body.OutputRef)
		// Expand the root alias to an absolute path when possible so inbox
		// "organize" actions work in HTTP-only mode (no shared loom.db).
		// Use the stored handoff config roots (same source the handoff
		// processing path uses) rather than raw env config.
		hc := s.loadHandoffConfig()
		if resolved, err := handoff.ResolveLocalRef(task.ResolvedRef, hc.MediaRoot, hc.WorkDir); err == nil {
			task.ResolvedRef = resolved
		}
		task.ResolvedLabel = strings.TrimSpace(body.OutputName)
		if task.ResolvedLabel == "" {
			task.ResolvedLabel = task.ResolvedRef
		}
	} else {
		task.ResolvedBackend = "p115"
		task.ResolvedRef = strings.TrimSpace(body.TargetCID)
		task.ResolvedLabel = strings.TrimSpace(body.OutputName)
		if task.ResolvedLabel == "" && task.TargetCID != "" {
			task.ResolvedLabel = "115 云端目录"
		}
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

	// Single processing path: when the notification carries a handoff manifest,
	// trigger the unified reconcile (which applies the OnNotifyMode policy).
	// Notifications without a manifest (e.g. plain offline downloads) only
	// queue the task into the inbox — never scan a whole download root.
	if !isDup && strings.TrimSpace(body.ManifestID) != "" {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			_, _ = s.reconcileHandoffOnce(ctx, false)
		}()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"accepted":       true,
		"deduped":        isDup,
		"on_notify_mode": cfg.OnNotifyMode,
		"task_id":        task.ID,
		"manifest_id":    strings.TrimSpace(body.ManifestID),
	})
}

// IsLoomCircuitOpen implements executor.LoomCircuitChecker. Under the
// Loom-hosted model the bridge circuit (shared-DB deployments) is still
// authoritative when available; otherwise the hosted status endpoint is
// consulted. Loom unreachable / 115 not connected counts as OPEN so a run
// pauses at the wave boundary instead of producing a batch of failures
// (the run can be resumed once Loom is back).
func (s *Server) IsLoomCircuitOpen(ctx context.Context) (bool, string) {
	// Union of both sources: open if either reports open. The bridge result
	// is only a fallback when no HTTP link is configured, never a shortcut
	// to "closed" while the hosted status is unreachable/open.
	bridgeOpen := false
	bridgeReopen := ""
	bridgeUsable := false
	if s.bridge != nil {
		if br, _ := s.bridge.SyncIfChanged(ctx); br.Available {
			bridgeUsable = true
			bridgeOpen = br.CircuitOpen
			bridgeReopen = br.CircuitReopenAt
		}
	}
	linkCfg := s.loadLoomLinkConfig()
	linkConfigured := linkCfg.Enabled && strings.TrimSpace(linkCfg.LoomURL) != ""
	if bridgeOpen {
		return true, bridgeReopen
	}
	if !linkConfigured {
		if bridgeUsable {
			return false, ""
		}
		return true, "loom_unreachable"
	}
	st, fresh := s.loomP115Status(ctx)
	if !fresh || st == nil {
		return true, "loom_unreachable"
	}
	if !st.Connected {
		return true, "loom_p115_not_connected"
	}
	if st.CircuitOpen {
		reopen := ""
		if st.ReopenAt != nil {
			reopen = *st.ReopenAt
		}
		return true, reopen
	}
	return false, ""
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
	cli := noRedirectClient(6 * time.Second)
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
		// Apply onto a fresh snapshot under the lock (cfg here is a stale
		// caller-provided copy; overwriting whole-config would clobber
		// concurrent LastNotifyAt / pairing changes).
		_ = s.updateLoomLinkConfig(func(cur *LoomLinkConfig) {
			cur.CloudRootCID = res.CloudRootCID
			cur.CloudRootName = res.CloudRootName
			cur.ExtractOutputCID = res.ExtractOutputCID
			cur.ExtractOutputName = res.ExtractOutputName
			cur.OfflineCID = res.OfflineCID
			cur.OfflineName = res.OfflineName
		})
	}
	if len(res.Items) > 0 {
		s.upsertLinkedLoomTasks(res.Items...)
	}
	return len(res.Items)
}

func (s *Server) markLoomTaskSorted(taskID int64, planID string) {
	if taskID <= 0 {
		return
	}
	_ = s.saveLoomTaskState(fmt.Sprintf("%d", taskID), loomTaskSortState{
		SortStatus: "sorted",
		LastPlanID: planID,
	})
	s.notifyLoomTaskSorted(taskID, planID)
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
		cli := noRedirectClient(6 * time.Second)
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
	cli := noRedirectClient(3 * time.Second)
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
