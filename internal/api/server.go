package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/cd2"
	"github.com/zaiwuli/loom-sorter/internal/config"
	"github.com/zaiwuli/loom-sorter/internal/events"
	"github.com/zaiwuli/loom-sorter/internal/executor"
	"github.com/zaiwuli/loom-sorter/internal/external"
	"github.com/zaiwuli/loom-sorter/internal/handoff"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/loombridge"
	"github.com/zaiwuli/loom-sorter/internal/ocr"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/scanner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// AppSettings holds general non-secret backend & root settings stored in kv_settings.
type AppSettings struct {
	LocalMediaRoot     string `json:"local_media_root"`
	LocalLibraryRoot   string `json:"local_library_root"`
	P115LibraryRootCID string `json:"p115_library_root_cid"`
	P115AuthSource     string `json:"p115_auth_source"` // loom | manual
	P115AccessMode     string `json:"p115_access_mode"` // auto | cd2 | p115
	// NotifyViaLoom gates forwarding Sorter notifications through Loom's
	// configured channels. Nil means enabled (default true).
	NotifyViaLoom *bool `json:"notify_via_loom,omitempty"`
	TrashRetentionDays int    `json:"trash_retention_days"`
	OCRURL             string `json:"ocr_url"`
	P115CookieSealed   string `json:"p115_cookie_sealed,omitempty"`
}

// Server wires together all loom-sorter subsystems behind a single HTTP mux.
type Server struct {
	cfg      config.Config
	store    *storage.Store
	bus      *events.Bus
	scanner  *scanner.Scanner
	exec     *executor.Executor
	handoff  *handoff.Consumer
	bridge   *loombridge.Bridge
	webFS    fs.FS

	mu           sync.RWMutex
	localBE      *adapter.LocalBackend
	cd2Cli       *cd2.Client
	cd2BE        *adapter.CD2Backend
	p115BE       *adapter.Cloud115Backend
	p115Source   string // loom_link | none
	riskMu       sync.Mutex
	riskCache    *handoff.LoomP115Status
	riskAt       time.Time
	riskWasOpen  bool
	riskKey      string
	reconcileMu  sync.Mutex
	reconcileAgain atomic.Bool
	reconcileForce atomic.Bool
	reloadMu     sync.Mutex
	linkDedupMu  sync.Mutex
	linkCfgMu    sync.Mutex
	// allowLoopbackLinks permits loopback loom_url values (same-host
	// non-Docker deployments / tests). Default false.
	allowLoopbackLinks bool
	ocrClient    *ocr.Client
	previewMu    sync.RWMutex
	previewSnaps map[string]cachedPreviewSnap

	stopCh chan struct{}
}

// NewServer initializes all stores, backends, default ruleset, crash recovery, and background reconcilers.
func NewServer(cfg config.Config, store *storage.Store, webFS fs.FS) (*Server, error) {
	bus := events.NewBus()
	s := &Server{
		cfg:     cfg,
		store:   store,
		bus:     bus,
		scanner: &scanner.Scanner{Store: store, Bus: bus},
		webFS:   webFS,
		stopCh:  make(chan struct{}),
	}

	// Ensure default RuleSet v1 exists.
	if _, ok, err := store.LatestRuleSet(); err != nil {
		return nil, err
	} else if !ok {
		if _, err := store.CreateRuleSetVersion(0, "system", "内置默认规则集 (sorter.rules/v1)", rules.DefaultRuleSetYAML()); err != nil {
			return nil, err
		}
	}

	// 115 access is hosted by Loom (single governor/circuit owner); Sorter
	// keeps no local governor or gateway anymore. See P115架构方案.md scheme B.

	s.previewSnaps = make(map[string]cachedPreviewSnap)
	s.bridge = loombridge.New(cfg.EffectiveLoomDataDir(), cfg.LoomSecretKey, func(_, cur loombridge.State) {
		s.applyLoomBridgeState(cur)
	})
	s.bridge.SetOnTasksChange(func(cur loombridge.State) {
		if s.bus != nil {
			s.bus.Publish("loom.bridge", map[string]any{
				"available":         cur.Available,
				"has_p115_cookie":   cur.HasP115Cookie,
				"circuit_open":      cur.CircuitOpen,
				"active_task_count": cur.ActiveTaskCount,
			})
		}
	})
	initBridge := s.bridge.SyncNow(context.Background())
	s.applyLoomBridgeState(initBridge)
	s.reloadBackends()
	s.handoff = handoff.NewConsumer(store, s.loadHandoffConfig)
	s.exec = executor.New(store, bus, s)
	s.exec.OnRunFinished = func(run storage.RunRecord, plan storage.PlanRecord) {
		s.notifyRunFinished(run, plan)
	}
	s.exec.OnRunPaused = func(run storage.RunRecord, reason string) {
		s.notifyRunPausedCircuit(run, reason)
	}

	// S-SAF-14: Crash recovery for any interrupted runs on startup
	backends := map[string]adapter.Backend{"local": s.localBE}
	if s.p115BE != nil {
		backends["p115"] = s.p115BE
	}
	if s.cd2BE != nil {
		backends["cd2"] = s.cd2BE
	}
	if n, err := s.exec.RecoverInterruptedRuns(context.Background(), backends); err == nil && n > 0 {
		s.logEvent("warn", "recovery", "启动检测到未完成运行，已执行崩溃恢复")
	}

	go s.handoffReconcileLoop()
	go s.loomBridgeSyncLoop()
	return s, nil
}

// Close gracefully stops background loops and gRPC connections.
func (s *Server) Close() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.mu.Lock()
	if s.cd2Cli != nil {
		_ = s.cd2Cli.Close()
		s.cd2Cli = nil
		s.cd2BE = nil
	}
	s.mu.Unlock()
}

func (s *Server) loadAppSettings() AppSettings {
	st := AppSettings{
		LocalMediaRoot:     s.cfg.MediaRoot,
		LocalLibraryRoot:   s.cfg.MediaRoot,
		P115LibraryRootCID: "0",
		TrashRetentionDays: s.cfg.TrashRetentionDays,
		OCRURL:             s.cfg.OCRURL,
	}
	_, _ = s.store.GetJSON("app_settings", &st)
	if st.LocalMediaRoot == "" {
		st.LocalMediaRoot = s.cfg.MediaRoot
	}
	if st.LocalLibraryRoot == "" {
		st.LocalLibraryRoot = st.LocalMediaRoot
	}
	if (st.P115LibraryRootCID == "" || st.P115LibraryRootCID == "0") && s.bridge != nil {
		if br := s.bridge.State(); br.Available && br.CloudRootCID != "" {
			st.P115LibraryRootCID = br.CloudRootCID
		}
	}
	if st.P115LibraryRootCID == "" {
		st.P115LibraryRootCID = "0"
	}
	if st.TrashRetentionDays < 7 || st.TrashRetentionDays > 90 {
		st.TrashRetentionDays = 30
	}
	// Manual-cookie auth is retired (115 is hosted by Loom): normalize any
	// legacy stored cookie away in the returned copy; the next settings
	// save persists the cleaned state.
	st.P115CookieSealed = ""
	st.P115AuthSource = "loom"
	if st.NotifyViaLoom == nil {
		v := true
		st.NotifyViaLoom = &v
	}
	if st.P115AccessMode != "auto" && st.P115AccessMode != "cd2" && st.P115AccessMode != "p115" {
		st.P115AccessMode = "auto"
	}
	return st
}

func (s *Server) loomLinkMode(br loombridge.State, link LoomLinkConfig) string {
	if br.Available {
		return "shared"
	}
	if link.Enabled && strings.TrimSpace(link.LoomURL) != "" {
		return "http"
	}
	return "none"
}

func (s *Server) effective115Backend() string {
	st := s.loadAppSettings()
	s.mu.RLock()
	cd2OK := s.cd2BE != nil
	p115OK := s.p115BE != nil
	s.mu.RUnlock()
	switch st.P115AccessMode {
	case "cd2":
		if cd2OK {
			return "cd2"
		}
		return "none"
	case "p115":
		if p115OK {
			return "p115"
		}
		return "none"
	default: // auto
		if cd2OK {
			return "cd2"
		}
		if p115OK {
			return "p115"
		}
		return "none"
	}
}

// effectiveLibraryRoot resolves the single active target library root and its human-readable source label.
func (s *Server) effectiveLibraryRoot(backend string) (string, string) {
	st := s.loadAppSettings()
	var br loombridge.State
	if s.bridge != nil {
		br = s.bridge.State()
	}
	effMeta := s.effectiveLoomMeta(br, s.loadLoomLinkConfig())

	switch backend {
	case "cd2":
		cd2St := s.loadCD2Settings()
		if r := strings.TrimSpace(cd2St.LibraryRoot); r != "" {
			return r, "本机设置"
		}
		if name := strings.TrimSpace(effMeta.CloudRootName); name != "" {
			base := strings.TrimRight(strings.TrimSpace(cd2St.RootPath), "/")
			return base + "/" + strings.TrimLeft(name, "/"), "来自云锦"
		}
		if r := strings.TrimSpace(cd2St.RootPath); r != "" {
			return r, "CD2 根目录"
		}
		return "/", "CD2 根目录"
	case "p115":
		if r := strings.TrimSpace(st.P115LibraryRootCID); r != "" && r != "0" {
			return r, "本机设置"
		}
		if r := strings.TrimSpace(effMeta.CloudRootCID); r != "" && r != "0" {
			return r, "来自云锦"
		}
		return "0", "115 根目录"
	default: // local
		if r := strings.TrimSpace(st.LocalLibraryRoot); r != "" && r != s.cfg.MediaRoot {
			return r, "本机设置"
		}
		if br.Available && strings.TrimSpace(br.LocalMediaRoot) != "" {
			return strings.TrimSpace(br.LocalMediaRoot), "来自云锦"
		}
		if r := strings.TrimSpace(st.LocalLibraryRoot); r != "" {
			return r, "本机设置"
		}
		return s.cfg.MediaRoot, "默认媒体目录"
	}
}

func (s *Server) loadHandoffConfig() handoff.Config {
	hc := handoff.Config{
		Enabled:     true,
		HandoffDir:  s.cfg.HandoffDir,
		LoomURL:     s.cfg.LoomURL,
		MediaRoot:   s.cfg.MediaRoot,
		WorkDir:     s.cfg.WorkDir,
		PollMinutes: 10,
	}
	_, _ = s.store.GetJSON("handoff_config", &hc)
	if hc.PollMinutes <= 0 {
		hc.PollMinutes = 10
	}
	if hc.MediaRoot == "" {
		hc.MediaRoot = s.cfg.MediaRoot
	}
	// A stored config saved with empty env-backed fields must not clobber the
	// deployment defaults (GetJSON unmarshals over the preset struct).
	if strings.TrimSpace(hc.HandoffDir) == "" {
		hc.HandoffDir = s.cfg.HandoffDir
	}
	if strings.TrimSpace(hc.LoomURL) == "" {
		hc.LoomURL = s.cfg.LoomURL
	}
	if hc.LoomTokenEnc == "" && s.cfg.LoomToken != "" {
		if sealed, err := s.store.Seal(s.cfg.LoomToken); err == nil {
			hc.LoomTokenEnc = sealed
		}
	}
	return hc
}

func (s *Server) loadGitConfig() external.GitConfig {
	gc := external.GitConfig{Branch: "main", TreesDir: "trees", PlansDir: "plans"}
	_, _ = s.store.GetJSON("git_config", &gc)
	return gc
}

func (s *Server) loomBridgeSyncLoop() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			if s.bridge == nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = s.bridge.SyncIfChanged(ctx)
			cancel()
		}
	}
}

func (s *Server) applyLoomBridgeState(br loombridge.State) {
	s.reloadBackends()
	if s.bus != nil {
		s.bus.Publish("loom.bridge", map[string]any{
			"available":         br.Available,
			"has_p115_cookie":   br.HasP115Cookie,
			"circuit_open":      br.CircuitOpen,
			"active_task_count": br.ActiveTaskCount,
		})
	}
}

// loomP115Status returns Loom's hosted-115 status with a 3s cache. The
// second return value reports freshness: it is false when the value came
// from stale cache after a failed fetch (display paths may still show it,
// but the circuit checker must treat non-fresh as unreachable). The cache
// is keyed by the link URL + secret fingerprint so re-pairing to a
// different Loom never serves the old endpoint's status.
func (s *Server) loomP115Status(ctx context.Context) (*handoff.LoomP115Status, bool) {
	linkCfg := s.loadLoomLinkConfig()
	if !linkCfg.Enabled || strings.TrimSpace(linkCfg.LoomURL) == "" {
		return nil, false
	}
	secret := s.linkSecret(linkCfg)
	key := linkCfg.LoomURL + "|" + secretFingerprint(secret)
	s.riskMu.Lock()
	if s.riskKey != key {
		s.riskKey = key
		s.riskCache = nil
		s.riskWasOpen = false
	}
	if s.riskCache != nil && time.Since(s.riskAt) < 3*time.Second {
		st := s.riskCache
		s.riskMu.Unlock()
		return st, true
	}
	s.riskMu.Unlock()
	if s.handoff == nil {
		return nil, false
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := s.handoff.FetchLoomP115Status(fetchCtx, linkCfg.LoomURL, secret)
	if err != nil {
		s.riskMu.Lock()
		defer s.riskMu.Unlock()
		if s.riskKey != key {
			return nil, false
		}
		return s.riskCache, false
	}
	s.riskMu.Lock()
	if s.riskKey != key {
		// Link config changed mid-fetch; don't poison the new key's cache.
		s.riskMu.Unlock()
		return st, true
	}
	wasOpen := s.riskWasOpen
	s.riskCache = st
	s.riskAt = time.Now()
	s.riskWasOpen = st.CircuitOpen
	s.riskMu.Unlock()
	if st.CircuitOpen && !wasOpen && s.bus != nil {
		reopen := ""
		if st.ReopenAt != nil {
			reopen = *st.ReopenAt
		}
		s.bus.Publish("p115.circuit", map[string]any{"circuit": "open", "code": st.CircuitCode, "reopen_at": reopen})
	}
	return st, true
}

func secretFingerprint(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}

func loomP115RiskMap(st *handoff.LoomP115Status) map[string]any {
	if st == nil {
		return map[string]any{
			"circuit_open": false, "circuit": "closed", "circuit_code": "",
			"hour_used": 0, "hour_limit": 0, "day_used": 0, "day_limit": 0,
			"total_calls": 0, "total_errors": 0,
		}
	}
	circuit := st.Circuit
	if circuit == "" {
		if st.CircuitOpen {
			circuit = "open"
		} else {
			circuit = "closed"
		}
	}
	return map[string]any{
		"circuit_open": st.CircuitOpen,
		"circuit":      circuit,
		"circuit_code": st.CircuitCode,
		"reopen_at":    st.ReopenAt,
		"hour_used":    st.HourUsed,
		"hour_limit":   st.HourLimit,
		"day_used":     st.DayUsed,
		"day_limit":    st.DayLimit,
		"total_calls":  0,
		"total_errors": 0,
	}
}

func (s *Server) reloadBackends() {
	// Serialize reloads (bridge callback, settings save, pairing paths can
	// race) so an older config snapshot can never overwrite a newer one.
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	s.riskMu.Lock()
	s.riskCache = nil
	s.riskWasOpen = false
	s.riskMu.Unlock()
	st := s.loadAppSettings()
	allowed := []string{st.LocalMediaRoot}
	addAllowed := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		for _, cur := range allowed {
			if cur == p {
				return
			}
		}
		allowed = append(allowed, p)
	}
	addAllowed(st.LocalLibraryRoot)
	addAllowed(s.cfg.WorkDir)
	var br loombridge.State
	if s.bridge != nil {
		br = s.bridge.State()
		addAllowed(br.LocalMediaRoot)
		addAllowed(br.LocalWorkDir)
		addAllowed(br.LocalExtractOutput)
	}
	localBE := adapter.NewLocalBackend(allowed, s.store.DataDir())

	// 115 operations are hosted by Loom: build the HTTP backend from the
	// loom_link pairing config only. The former manual-Cookie and shared-DB
	// bridge Cookie modes are retired (stored settings remain inert).
	var p115BE *adapter.Cloud115Backend
	p115Src := "none"
	linkCfgForBE := s.loadLoomLinkConfig()
	if linkCfgForBE.Enabled && strings.TrimSpace(linkCfgForBE.LoomURL) != "" && s.linkSecret(linkCfgForBE) != "" {
		p115BE = adapter.NewCloud115Backend(linkCfgForBE.LoomURL, s.linkSecret(linkCfgForBE))
		p115Src = "loom_link"
	}

	var newCD2Cli *cd2.Client
	var newCD2BE *adapter.CD2Backend
	cd2St := s.loadCD2Settings()
	if cd2St.Enabled && strings.TrimSpace(cd2St.Address) != "" {
		var pass, tok string
		if cd2St.PasswordSealed != "" {
			pass, _ = s.store.Unseal(cd2St.PasswordSealed)
		}
		if cd2St.APITokenSealed != "" {
			tok, _ = s.store.Unseal(cd2St.APITokenSealed)
		}
		if c, err := cd2.NewClient(cd2.Config{
			Address:       cd2St.Address,
			Username:      cd2St.Username,
			Password:      pass,
			APIToken:      tok,
			MinIntervalMs: cd2St.MinIntervalMs,
		}); err == nil {
			newCD2Cli = c
			newCD2BE = adapter.NewCD2Backend(c, cd2St.RootPath)
		}
	}

	s.mu.Lock()
	oldCD2Cli := s.cd2Cli
	s.localBE = localBE
	s.cd2Cli = newCD2Cli
	s.cd2BE = newCD2BE
	s.p115BE = p115BE
	s.p115Source = p115Src
	s.ocrClient = ocr.NewClient(st.OCRURL)
	s.mu.Unlock()
	if oldCD2Cli != nil {
		_ = oldCD2Cli.Close()
	}
}

func (s *Server) backendFor(kind string) (adapter.Backend, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch kind {
	case "local":
		return s.localBE, nil
	case "cd2":
		if s.cd2BE == nil {
			return nil, httpError("CD2_NOT_CONNECTED")
		}
		return s.cd2BE, nil
	case "p115":
		if s.p115BE == nil {
			return nil, httpError("P115_NOT_CONNECTED")
		}
		return s.p115BE, nil
	default:
		return nil, httpError("UNSUPPORTED_BACKEND")
	}
}

func (s *Server) currentRuleSet() (*rules.RuleSet, storage.RuleSetRecord, error) {
	rec, ok, err := s.store.LatestRuleSet()
	if err != nil || !ok {
		return nil, rec, httpError("RULESET_NOT_FOUND")
	}
	rs, err := rules.ParseYAML(rec.BodyYAML)
	if err != nil {
		return nil, rec, err
	}
	rs.Version = rec.Version
	return rs, rec, nil
}

// Handler builds the complete HTTP router with auth middleware and panic recovery.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Core & Telemetry
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/overview", s.handleOverview)
	mux.HandleFunc("GET /api/v1/loom-bridge", s.handleGetLoomBridge)
	mux.HandleFunc("POST /api/v1/loom-bridge/sync", s.handleSyncLoomBridge)
	mux.HandleFunc("GET /api/v1/loom-tasks", s.handleListLoomTasks)
	mux.HandleFunc("POST /api/v1/loom-tasks/{id}/status", s.handleUpdateLoomTaskStatus)
	mux.HandleFunc("POST /api/v1/loom-tasks/{id}/resolve-cd2", s.handleResolveLoomTaskCD2)

	// Bidirectional HTTP Link with Loom
	mux.HandleFunc("GET /api/v1/link", s.handleGetLink)
	mux.HandleFunc("PUT /api/v1/link", s.handleSaveLink)
	mux.HandleFunc("POST /api/v1/link/pair", s.handlePairWithLoom)
	mux.HandleFunc("POST /api/v1/link/handshake", s.handleLinkHandshake)
	mux.HandleFunc("POST /api/v1/link/notify", s.handleLinkNotify)

	// Workbench: Directory Browse, Folder Policies & In-Memory Live Preview
	mux.HandleFunc("GET /api/v1/browse", s.handleBrowse)
	mux.HandleFunc("GET /api/v1/folder-policies", s.handleListFolderPolicies)
	mux.HandleFunc("PUT /api/v1/folder-policies", s.handleUpsertFolderPolicy)
	mux.HandleFunc("DELETE /api/v1/folder-policies", s.handleDeleteFolderPolicy)
	mux.HandleFunc("POST /api/v1/workbench/preview", s.handleWorkbenchPreview)
	mux.HandleFunc("POST /api/v1/workbench/execute", s.handleWorkbenchExecute)
	mux.HandleFunc("GET /api/v1/events", s.handleSSE)
	mux.HandleFunc("GET /api/v1/logs", s.handleLogs)
	mux.HandleFunc("DELETE /api/v1/logs", s.handleClearLogs)

	// Sources, Scans, Snapshots, Handoff, Legacy Migration
	mux.HandleFunc("GET /api/v1/sources", s.handleListSources)
	mux.HandleFunc("POST /api/v1/sources", s.handleSaveSource)
	mux.HandleFunc("DELETE /api/v1/sources/{id}", s.handleDeleteSource)
	mux.HandleFunc("GET /api/v1/scans", s.handleListScans)
	mux.HandleFunc("POST /api/v1/scans", s.handleStartOrResumeScan)
	mux.HandleFunc("GET /api/v1/snapshots", s.handleListSnapshots)
	mux.HandleFunc("GET /api/v1/snapshots/{id}", s.handleGetSnapshot)
	mux.HandleFunc("GET /api/v1/handoff/inbox", s.handleHandoffInbox)
	mux.HandleFunc("POST /api/v1/handoff/poll", s.handleHandoffPoll)
	mux.HandleFunc("POST /api/v1/handoff/webhook", s.handleHandoffWebhook)
	mux.HandleFunc("GET /api/v1/handoff/loom-status", s.handleLoomStatus)
	mux.HandleFunc("POST /api/v1/migration/import", s.handleLegacyImport)

	// Rules & RulePatch
	mux.HandleFunc("GET /api/v1/rules", s.handleGetRules)
	mux.HandleFunc("PUT /api/v1/rules", s.handleSaveRules)
	mux.HandleFunc("POST /api/v1/rules/render", s.handleRenderRules)
	mux.HandleFunc("GET /api/v1/rules/versions", s.handleListRuleVersions)
	mux.HandleFunc("GET /api/v1/rules/diff", s.handleDiffRules)
	mux.HandleFunc("POST /api/v1/rules/restore", s.handleRestoreRuleVersion)
	mux.HandleFunc("POST /api/v1/rules/test", s.handleTestRules)
	mux.HandleFunc("POST /api/v1/rules/impact", s.handleRuleImpact)
	mux.HandleFunc("GET /api/v1/rule-patches", s.handleListRulePatches)
	mux.HandleFunc("POST /api/v1/rule-patches", s.handleCreateRulePatch)
	mux.HandleFunc("POST /api/v1/rule-patches/{id}/apply", s.handleApplyRulePatch)

	// Plans & Overrides & Approval
	mux.HandleFunc("POST /api/v1/plans/preview", s.handlePreviewPlan)
	mux.HandleFunc("POST /api/v1/plans/fold-date-dirs", s.handleFoldDateDirsPlan)
	mux.HandleFunc("GET /api/v1/plans", s.handleListPlans)
	mux.HandleFunc("GET /api/v1/plans/{id}", s.handleGetPlan)
	mux.HandleFunc("POST /api/v1/plans/{id}/override", s.handleOverridePlan)
	mux.HandleFunc("POST /api/v1/plans/{id}/approve", s.handleApprovePlan)
	mux.HandleFunc("POST /api/v1/plans/{id}/run", s.handleRunPlan)
	mux.HandleFunc("POST /api/v1/plans/{id}/discard", s.handleDiscardPlan)

	// Runs, Journal, Rollback, Trash & Purge
	mux.HandleFunc("POST /api/v1/plans/{id}/execute", s.handleExecutePlan)
	mux.HandleFunc("GET /api/v1/runs", s.handleListRuns)
	mux.HandleFunc("GET /api/v1/runs/{id}", s.handleGetRun)
	mux.HandleFunc("GET /api/v1/runs/{id}/journal", s.handleGetRunJournal)
	mux.HandleFunc("POST /api/v1/runs/{id}/pause", s.handlePauseRun)
	mux.HandleFunc("POST /api/v1/runs/{id}/resume", s.handleResumeRun)
	mux.HandleFunc("POST /api/v1/runs/{id}/abort", s.handleAbortRun)
	mux.HandleFunc("POST /api/v1/runs/{id}/rollback", s.handleBuildRollbackPlan)
	mux.HandleFunc("GET /api/v1/trash", s.handleListTrash)
	mux.HandleFunc("POST /api/v1/trash/purge-plan", s.handleBuildPurgePlan)

	// External AI / Git / Text-Tree
	mux.HandleFunc("POST /api/v1/external/export-snapshot", s.handleExportSnapshot)
	mux.HandleFunc("POST /api/v1/external/import-tree", s.handleImportTextTree)
	mux.HandleFunc("POST /api/v1/external/preview-tree", s.handlePreviewTextTree)
	mux.HandleFunc("POST /api/v1/external/import-proposal", s.handleImportProposal)
	mux.HandleFunc("POST /api/v1/external/decode-loom1", s.handleDecodeLOOM1)
	mux.HandleFunc("POST /api/v1/external/git/push-tree", s.handleGitPushTree)
	mux.HandleFunc("GET /api/v1/external/git/plans", s.handleGitListPlans)
	mux.HandleFunc("POST /api/v1/external/git/pull-plan", s.handleGitPullPlan)

	// CD2, Plugins, Settings, Tokens, LibraryIndex
	mux.HandleFunc("POST /api/v1/cd2/test", s.handleTestCD2)
	mux.HandleFunc("GET /api/v1/plugins", s.handleGetPlugins)
	mux.HandleFunc("PUT /api/v1/plugins/{id}", s.handleSavePlugin)
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings", s.handleSaveSettings)
	mux.HandleFunc("GET /api/v1/tokens", s.handleListTokens)
	mux.HandleFunc("POST /api/v1/tokens", s.handleCreateToken)
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", s.handleDeleteToken)
	mux.HandleFunc("POST /api/v1/library-index/sync", s.handleSyncLibraryIndex)

	// Embedded SPA static files
	mux.Handle("/", s.spaHandler())

	return s.recoverMiddleware(s.authMiddleware(mux))
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logEvent("error", "http", "internal panic recovered")
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "INTERNAL", "message": "服务内部错误，请查看运行日志"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/handoff/webhook" || r.URL.Path == "/api/v1/link/handshake" || r.URL.Path == "/api/v1/link/notify" {
			next.ServeHTTP(w, r)
			return
		}
		if !s.store.HasAnyAPIToken() {
			next.ServeHTTP(w, r)
			return
		}
		if isSameOriginBrowser(r) {
			next.ServeHTTP(w, r)
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			tok := strings.TrimSpace(auth[7:])
			if s.store.ValidateAPIToken(tok) {
				next.ServeHTTP(w, r)
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "UNAUTHORIZED", "message": "需要有效的 Bearer API 令牌"})
	})
}

func isSameOriginBrowser(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	if orig := r.Header.Get("Origin"); orig != "" {
		if u, err := url.Parse(orig); err == nil && strings.EqualFold(u.Host, r.Host) {
			return true
		}
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		if u, err := url.Parse(ref); err == nil && strings.EqualFold(u.Host, r.Host) {
			return true
		}
	}
	return false
}

func (s *Server) spaHandler() http.Handler {
	if s.webFS == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("loom-sorter API running"))
		})
	}
	fileServer := http.FileServer(http.FS(s.webFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.webFS, p); err == nil {
			fileServer.ServeHTTP(w, r)
			return
		}
		// Fallback to index.html for SPA routes
		raw, err := fs.ReadFile(s.webFS, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(raw)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	hasP115BE := s.p115BE != nil
	cd2Connected := s.cd2BE != nil
	ocrOn := s.ocrClient != nil && s.ocrClient.Enabled()
	s.mu.RUnlock()
	st, stFresh := s.loomP115Status(r.Context())
	p115Connected := hasP115BE && stFresh && st != nil && st.Connected
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"service":        "loom-sorter",
		"version":        s.cfg.Version,
		"cd2_connected":  cd2Connected,
		"p115_connected": p115Connected,
		"p115_risk":      loomP115RiskMap(st),
		"ocr_enabled":    ocrOn,
		"ts":             id.NowUTC(),
	})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	plans, _ := s.store.ListPlans(10)
	runs, _ := s.store.ListRuns(10)
	inbox, _ := s.store.ListHandoffConsumed(10)
	sources, _ := s.store.ListSources()
	_, ruleRec, _ := s.currentRuleSet()
	loomCtx, loomCancel := context.WithTimeout(r.Context(), 3*time.Second)
	loomSt, _ := s.handoff.FetchLoomStatus(loomCtx)
	loomCancel()

	st := s.loadAppSettings()
	cd2St := s.loadCD2Settings()
	localIdxCount, _ := s.store.CountLibraryIndex("local", st.LocalLibraryRoot)
	p115IdxCount, _ := s.store.CountLibraryIndex("p115", st.P115LibraryRootCID)
	cd2IdxCount, _ := s.store.CountLibraryIndex("cd2", cd2St.LibraryRoot)

	draftCount := 0
	for _, p := range plans {
		if p.Status == "draft" || p.Status == "approved" {
			draftCount++
		}
	}
	var bridgeSt loombridge.State
	if s.bridge != nil {
		bridgeSt, _ = s.bridge.SyncIfChanged(r.Context())
	}
	s.mu.RLock()
	hasP115BE := s.p115BE != nil
	p115Src := s.p115Source
	cd2Connected := s.cd2BE != nil
	s.mu.RUnlock()
	p115St, p115StFresh := s.loomP115Status(r.Context())
	p115Connected := hasP115BE && p115StFresh && p115St != nil && p115St.Connected
	linkCfg := s.loadLoomLinkConfig()
	linkMode := s.loomLinkMode(bridgeSt, linkCfg)
	eff115 := s.effective115Backend()
	locRoot, locSrc := s.effectiveLibraryRoot("local")
	p115Root, p115RootSrc := s.effectiveLibraryRoot("p115")
	cd2Root, cd2RootSrc := s.effectiveLibraryRoot("cd2")
	writeJSON(w, http.StatusOK, map[string]any{
		"version":               s.cfg.Version,
		"pending_plans":         draftCount,
		"recent_plans":          plans,
		"recent_runs":           runs,
		"recent_handoff":        inbox,
		"sources_count":         len(sources),
		"ruleset_ver":           ruleRec.Version,
		"cd2_connected":         cd2Connected,
		"cd2_address":           cd2St.Address,
		"cd2_root_path":         cd2St.RootPath,
		"cd2_library_root":      cd2St.LibraryRoot,
		"p115_connected":        p115Connected,
		"p115_source":           p115Src,
		"p115_auth_source":      st.P115AuthSource,
		"p115_access_mode":      st.P115AccessMode,
		"effective_115_backend": eff115,
		"p115_risk":             loomP115RiskMap(p115St),
		"loom_link_mode":        linkMode,
		"loom_status":           loomSt,
		"loom_bridge":           bridgeSt,
		"loom_link": map[string]any{
			"enabled":             linkCfg.Enabled,
			"loom_url":            linkCfg.LoomURL,
			"on_notify_mode":      linkCfg.OnNotifyMode,
			"allow_auto_execute":  linkCfg.AllowAutoExecute,
			"cloud_root_name":     linkCfg.CloudRootName,
			"extract_output_name": linkCfg.ExtractOutputName,
			"last_paired_at":      linkCfg.LastPairedAt,
			"last_notify_at":      linkCfg.LastNotifyAt,
		},
		"effective_library_roots": map[string]any{
			"local": map[string]string{"root": locRoot, "source": locSrc},
			"p115":  map[string]string{"root": p115Root, "source": p115RootSrc},
			"cd2":   map[string]string{"root": cd2Root, "source": cd2RootSrc},
		},
		"library_index": map[string]int{"local": localIdxCount, "p115": p115IdxCount, "cd2": cd2IdxCount},
		"plugins":       s.loadPluginStates(),
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	ch, unsub := s.bus.Subscribe(64)
	defer unsub()

	_, _ = w.Write([]byte("event: hello\ndata: {\"ok\":true}\n\n"))
	flusher.Flush()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = w.Write([]byte(": keepalive\n\n"))
			flusher.Flush()
		case ev, open := <-ch:
			if !open {
				return
			}
			b, _ := json.Marshal(ev)
			_, _ = w.Write([]byte("event: " + ev.Type + "\ndata: " + string(b) + "\n\n"))
			flusher.Flush()
		}
	}
}

func (s *Server) handleLogs(w http.ResponseWriter, _ *http.Request) {
	logs, err := s.store.ListLogs(250)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": logs})
}

func (s *Server) handleClearLogs(w http.ResponseWriter, _ *http.Request) {
	_ = s.store.ClearLogs()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, _ *http.Request) {
	st := s.loadAppSettings()
	cd2St := s.loadCD2Settings()
	hc := s.loadHandoffConfig()
	gc := s.loadGitConfig()
	s.mu.RLock()
	p115Src := s.p115Source
	cd2Connected := s.cd2BE != nil
	s.mu.RUnlock()
	var bridgeSt loombridge.State
	if s.bridge != nil {
		bridgeSt = s.bridge.State()
	}
	// Never echo plaintext secrets (S-SEC-02)
	writeJSON(w, http.StatusOK, map[string]any{
		"loom_bridge":     bridgeSt,
		"sorter_data_dir": s.store.DataDir(),
		"cd2": map[string]any{
			"enabled":           cd2St.Enabled,
			"connected":         cd2Connected,
			"address":           cd2St.Address,
			"username":          cd2St.Username,
			"has_password":      cd2St.PasswordSealed != "",
			"has_api_token":     cd2St.APITokenSealed != "",
			"root_path":         cd2St.RootPath,
			"library_root":      cd2St.LibraryRoot,
			"p115_mount_prefix": cd2St.P115MountPrefix,
			"loom_extract_path": cd2St.LoomExtractPath,
			"loom_offline_path": cd2St.LoomOfflinePath,
			"min_interval_ms":   cd2St.MinIntervalMs,
		},
		"app": map[string]any{
			"local_media_root":      st.LocalMediaRoot,
			"local_library_root":    st.LocalLibraryRoot,
			"p115_library_root_cid": st.P115LibraryRootCID,
			"p115_auth_source":      st.P115AuthSource,
			"p115_access_mode":      st.P115AccessMode,
			"effective_115_backend": s.effective115Backend(),
			"trash_retention_days":  st.TrashRetentionDays,
			"ocr_url":               st.OCRURL,
			"notify_via_loom":       st.NotifyViaLoom == nil || *st.NotifyViaLoom,
			"has_p115_cookie":       false,
			"p115_source":           p115Src,
		},
		"handoff": map[string]any{
			"enabled":            hc.Enabled,
			"handoff_dir":        hc.HandoffDir,
			"loom_url":           hc.LoomURL,
			"poll_minutes":       hc.PollMinutes,
			"has_loom_token":     hc.LoomTokenEnc != "",
			"has_webhook_secret": hc.WebhookSecEnc != "",
		},
		"git": map[string]any{
			"enabled":               gc.Enabled,
			"repo":                  gc.Repo,
			"branch":                gc.Branch,
			"trees_dir":             gc.TreesDir,
			"plans_dir":             gc.PlansDir,
			"proxy_url":             gc.ProxyURL,
			"auto_clean_after_exec": gc.AutoCleanAfterExec,
			"has_token":             gc.TokenSealed != "",
		},
	})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// Pointer fields: nil = field absent (keep existing value), non-nil
		// (including pointer to "") = explicit update/clear. This makes
		// partial PUTs safe against wiping sibling settings.
		CD2 *struct {
			Enabled         *bool   `json:"enabled"`
			Address         *string `json:"address"`
			Username        *string `json:"username"`
			Password        *string `json:"password"`
			ClearPassword   bool    `json:"clear_password"`
			APIToken        *string `json:"api_token"`
			ClearAPIToken   bool    `json:"clear_api_token"`
			RootPath        *string `json:"root_path"`
			LibraryRoot     *string `json:"library_root"`
			P115MountPrefix *string `json:"p115_mount_prefix"`
			LoomExtractPath *string `json:"loom_extract_path"`
			LoomOfflinePath *string `json:"loom_offline_path"`
			MinIntervalMs   *int    `json:"min_interval_ms"`
		} `json:"cd2"`
		App *struct {
			LocalMediaRoot     *string `json:"local_media_root"`
			LocalLibraryRoot   *string `json:"local_library_root"`
			P115LibraryRootCID *string `json:"p115_library_root_cid"`
			P115AuthSource     *string `json:"p115_auth_source"`
			P115AccessMode     *string `json:"p115_access_mode"`
			TrashRetentionDays *int    `json:"trash_retention_days"`
			OCRURL             *string `json:"ocr_url"`
			NotifyViaLoom      *bool   `json:"notify_via_loom"`
		} `json:"app"`
		Handoff *struct {
			Enabled            bool   `json:"enabled"`
			HandoffDir         string `json:"handoff_dir"`
			LoomURL            string `json:"loom_url"`
			PollMinutes        int    `json:"poll_minutes"`
			LoomToken          string `json:"loom_token"`
			ClearLoomToken     bool   `json:"clear_loom_token"`
			WebhookSecret      string `json:"webhook_secret"`
			ClearWebhookSecret bool   `json:"clear_webhook_secret"`
		} `json:"handoff"`
		Git *struct {
			Enabled            bool   `json:"enabled"`
			Repo               string `json:"repo"`
			Branch             string `json:"branch"`
			TreesDir           string `json:"trees_dir"`
			PlansDir           string `json:"plans_dir"`
			ProxyURL           string `json:"proxy_url"`
			AutoCleanAfterExec bool   `json:"auto_clean_after_exec"`
			Token              string `json:"token"`
			ClearToken         bool   `json:"clear_token"`
		} `json:"git"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	if body.CD2 != nil {
		cur := s.loadCD2Settings()
		if body.CD2.Enabled != nil {
			cur.Enabled = *body.CD2.Enabled
		}
		if body.CD2.Address != nil {
			cur.Address = strings.TrimSpace(*body.CD2.Address)
		}
		if body.CD2.Username != nil {
			cur.Username = strings.TrimSpace(*body.CD2.Username)
		}
		if body.CD2.RootPath != nil && strings.TrimSpace(*body.CD2.RootPath) != "" {
			cur.RootPath = adapter.CleanCD2Path(*body.CD2.RootPath)
		}
		if body.CD2.LibraryRoot != nil {
			if strings.TrimSpace(*body.CD2.LibraryRoot) == "" {
				cur.LibraryRoot = ""
			} else {
				cur.LibraryRoot = adapter.CleanCD2Path(*body.CD2.LibraryRoot)
			}
		}
		if body.CD2.P115MountPrefix != nil && strings.TrimSpace(*body.CD2.P115MountPrefix) != "" {
			cur.P115MountPrefix = adapter.CleanCD2Path(*body.CD2.P115MountPrefix)
		}
		if body.CD2.LoomExtractPath != nil {
			cur.LoomExtractPath = strings.TrimSpace(*body.CD2.LoomExtractPath)
			if cur.LoomExtractPath != "" {
				cur.LoomExtractPath = adapter.CleanCD2Path(cur.LoomExtractPath)
			}
		}
		if body.CD2.LoomOfflinePath != nil {
			cur.LoomOfflinePath = strings.TrimSpace(*body.CD2.LoomOfflinePath)
			if cur.LoomOfflinePath != "" {
				cur.LoomOfflinePath = adapter.CleanCD2Path(cur.LoomOfflinePath)
			}
		}
		if body.CD2.MinIntervalMs != nil && *body.CD2.MinIntervalMs >= 50 && *body.CD2.MinIntervalMs <= 10000 {
			cur.MinIntervalMs = *body.CD2.MinIntervalMs
		}
		if body.CD2.ClearPassword {
			cur.PasswordSealed = ""
		} else if body.CD2.Password != nil && *body.CD2.Password != "" {
			sealed, err := s.store.Seal(*body.CD2.Password)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "SEAL_ERROR", err.Error())
				return
			}
			cur.PasswordSealed = sealed
		}
		if body.CD2.ClearAPIToken {
			cur.APITokenSealed = ""
		} else if body.CD2.APIToken != nil && strings.TrimSpace(*body.CD2.APIToken) != "" {
			sealed, err := s.store.Seal(strings.TrimSpace(*body.CD2.APIToken))
			if err != nil {
				writeErr(w, http.StatusInternalServerError, "SEAL_ERROR", err.Error())
				return
			}
			cur.APITokenSealed = sealed
		}
		_ = s.store.SetJSON("cd2_settings", cur)
		s.reloadBackends()
	}

	if body.App != nil {
		cur := s.loadAppSettings()
		if body.App.LocalMediaRoot != nil {
			cur.LocalMediaRoot = *body.App.LocalMediaRoot
		}
		if body.App.LocalLibraryRoot != nil {
			cur.LocalLibraryRoot = *body.App.LocalLibraryRoot
		}
		if body.App.P115LibraryRootCID != nil {
			cur.P115LibraryRootCID = *body.App.P115LibraryRootCID
		}
		if body.App.P115AuthSource != nil && (*body.App.P115AuthSource == "loom" || *body.App.P115AuthSource == "manual") {
			cur.P115AuthSource = *body.App.P115AuthSource
		}
		if body.App.P115AccessMode != nil && (*body.App.P115AccessMode == "auto" || *body.App.P115AccessMode == "cd2" || *body.App.P115AccessMode == "p115") {
			cur.P115AccessMode = *body.App.P115AccessMode
		}
		if body.App.TrashRetentionDays != nil && *body.App.TrashRetentionDays >= 7 && *body.App.TrashRetentionDays <= 90 {
			cur.TrashRetentionDays = *body.App.TrashRetentionDays
		}
		if body.App.OCRURL != nil {
			cur.OCRURL = strings.TrimRight(strings.TrimSpace(*body.App.OCRURL), "/")
		}
		// Manual 115 Cookie is retired: always clear any legacy sealed value
		// on save (Loom owns the 115 connection and circuit state). Any
		// p115_cookie sent by older clients is ignored.
		cur.P115CookieSealed = ""
		cur.P115AuthSource = "loom"
		if body.App.NotifyViaLoom != nil {
			v := *body.App.NotifyViaLoom
			cur.NotifyViaLoom = &v
		}
		_ = s.store.SetJSON("app_settings", cur)
		s.reloadBackends()
	}

	if body.Handoff != nil {
		cur := s.loadHandoffConfig()
		cur.Enabled = body.Handoff.Enabled
		cur.HandoffDir = strings.TrimSpace(body.Handoff.HandoffDir)
		cur.LoomURL = strings.TrimRight(strings.TrimSpace(body.Handoff.LoomURL), "/")
		if body.Handoff.PollMinutes > 0 {
			cur.PollMinutes = body.Handoff.PollMinutes
		}
		if body.Handoff.ClearLoomToken {
			cur.LoomTokenEnc = ""
		} else if strings.TrimSpace(body.Handoff.LoomToken) != "" {
			if sealed, err := s.store.Seal(strings.TrimSpace(body.Handoff.LoomToken)); err == nil {
				cur.LoomTokenEnc = sealed
			}
		}
		if body.Handoff.ClearWebhookSecret {
			cur.WebhookSecEnc = ""
		} else if strings.TrimSpace(body.Handoff.WebhookSecret) != "" {
			if sealed, err := s.store.Seal(strings.TrimSpace(body.Handoff.WebhookSecret)); err == nil {
				cur.WebhookSecEnc = sealed
			}
		}
		_ = s.store.SetJSON("handoff_config", cur)
	}

	if body.Git != nil {
		cur := s.loadGitConfig()
		cur.Enabled = body.Git.Enabled
		cur.Repo = strings.TrimSpace(body.Git.Repo)
		cur.Branch = strings.TrimSpace(body.Git.Branch)
		cur.TreesDir = strings.TrimSpace(body.Git.TreesDir)
		cur.PlansDir = strings.TrimSpace(body.Git.PlansDir)
		cur.ProxyURL = strings.TrimSpace(body.Git.ProxyURL)
		cur.AutoCleanAfterExec = body.Git.AutoCleanAfterExec
		if body.Git.ClearToken {
			cur.TokenSealed = ""
		} else if strings.TrimSpace(body.Git.Token) != "" {
			if sealed, err := s.store.Seal(strings.TrimSpace(body.Git.Token)); err == nil {
				cur.TokenSealed = sealed
			}
		}
		_ = s.store.SetJSON("git_config", cur)
	}

	s.logEvent("info", "settings", "系统设置已更新")
	s.handleGetSettings(w, r)
}

func (s *Server) handleListTokens(w http.ResponseWriter, _ *http.Request) {
	list, err := s.store.ListAPITokens()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if strings.TrimSpace(body.Name) == "" {
		body.Name = "API 令牌"
	}
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	plaintext := "srt_" + hex.EncodeToString(raw)
	tok, err := s.store.CreateAPIToken(body.Name, plaintext, body.Scope)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": tok, "plaintext": plaintext})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteAPIToken(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSyncLibraryIndex(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Backend     string `json:"backend"`
		LibraryRoot string `json:"library_root"`
		MaxItems    int    `json:"max_items"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Backend == "" {
		body.Backend = "local"
	}
	st := s.loadAppSettings()
	if body.LibraryRoot == "" {
		switch body.Backend {
		case "p115":
			body.LibraryRoot = st.P115LibraryRootCID
		case "cd2":
			body.LibraryRoot = s.loadCD2Settings().LibraryRoot
		default:
			body.LibraryRoot = st.LocalLibraryRoot
		}
	}
	if body.MaxItems <= 0 {
		body.MaxItems = 2000
	}
	be, err := s.backendFor(body.Backend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "后端未配置")
		return
	}
	rs, _, _ := s.currentRuleSet()
	_, snap, err := s.scanner.RunScan(r.Context(), be, rs, scanner.StartOptions{
		RootRef:         body.LibraryRoot,
		TimeBudgetSec:   60,
		MaxDirs:         120,
		MaxItems:        body.MaxItems,
		ComputeLocalSHA: true,
	}, "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SCAN_FAILED", err.Error())
		return
	}
	var entries []storage.LibraryIndexEntry
	now := id.NowUTC()
	for _, it := range snap.Items {
		if it.Kind == "file" && it.SHA1 != "" && it.Size > 0 {
			ref := it.BackendRef.Path
			if snap.Backend == "p115" {
				ref = "fid:" + it.BackendRef.FID
			}
			entries = append(entries, storage.LibraryIndexEntry{
				Backend:     snap.Backend,
				LibraryRoot: body.LibraryRoot,
				SHA1:        it.SHA1,
				Size:        it.Size,
				Ref:         ref,
				Name:        it.Name,
				UpdatedAt:   now,
			})
		}
	}
	if err := s.store.UpsertLibraryIndex(entries); err != nil {
		writeErr(w, http.StatusInternalServerError, "INDEX_ERROR", err.Error())
		return
	}
	s.logEvent("info", "index", "成品库 SHA1 指纹索引同步完成")
	writeJSON(w, http.StatusOK, map[string]any{"indexed": len(entries), "snapshot_id": snap.ID})
}

func (s *Server) logEvent(level, topic, msg string) {
	s.store.AppendLog(level, topic, msg)
	s.bus.Publish("log", map[string]any{"level": level, "topic": topic, "message": msg})
}

type simpleErr string

func (e simpleErr) Error() string { return string(e) }
func httpError(code string) error { return simpleErr(code) }

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": code, "message": msg})
}

func listTrashDirsLocal(libraryRoot string) []map[string]any {
	trashRoot := filepath.Join(libraryRoot, ".sorter-trash")
	entries, err := os.ReadDir(trashRoot)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, _ := e.Info()
		mod := ""
		if info != nil {
			mod = id.FormatUTC(info.ModTime())
		}
		out = append(out, map[string]any{
			"run_id":     e.Name(),
			"path":       filepath.Join(trashRoot, e.Name()),
			"updated_at": mod,
		})
	}
	return out
}
