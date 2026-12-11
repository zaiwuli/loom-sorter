package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/handoff"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/scanner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func (s *Server) handleListSources(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.ListSources()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleSaveSource(w http.ResponseWriter, r *http.Request) {
	var src storage.Source
	if err := json.NewDecoder(r.Body).Decode(&src); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if src.Kind == "" {
		src.Kind = "manual"
	}
	if src.Backend != "local" && src.Backend != "p115" && src.Backend != "cd2" {
		writeErr(w, http.StatusBadRequest, "INVALID_BACKEND", "backend 必须为 local、p115 或 cd2")
		return
	}
	if strings.TrimSpace(src.RootRef) == "" {
		writeErr(w, http.StatusBadRequest, "ROOT_REF_REQUIRED", "root_ref 不能为空")
		return
	}
	if src.Backend == "local" {
		s.mu.RLock()
		lb := s.localBE
		s.mu.RUnlock()
		if _, err := lb.ValidatePath(src.RootRef); err != nil {
			writeErr(w, http.StatusBadRequest, "PATH_SANDBOX_REJECTED", err.Error())
			return
		}
	}
	saved, err := s.store.SaveSource(src)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteSource(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteSource(r.PathValue("id")); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListScans(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.ListScanJobs(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleStartOrResumeScan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SourceID        string `json:"source_id"`
		Backend         string `json:"backend"`
		RootRef         string `json:"root_ref"`
		ResumeJobID     string `json:"resume_job_id"`
		TimeBudgetSec   int    `json:"time_budget_sec"`
		MaxDirs         int    `json:"max_dirs"`
		MaxItems        int    `json:"max_items"`
		ComputeLocalSHA bool   `json:"compute_local_sha1"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if body.SourceID != "" && body.RootRef == "" {
		if src, ok, _ := s.store.GetSource(body.SourceID); ok {
			body.Backend = src.Backend
			body.RootRef = src.RootRef
		}
	}
	if body.ResumeJobID != "" && body.Backend == "" {
		if job, ok, _ := s.store.GetScanJob(body.ResumeJobID); ok {
			body.Backend = job.Backend
			body.RootRef = job.RootRef
		}
	}
	if body.Backend == "" {
		body.Backend = "local"
	}
	be, err := s.backendFor(body.Backend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "后端未就绪")
		return
	}
	rs, _, _ := s.currentRuleSet()

	// Pull Loom active_offline_cids from both loombridge and handoff API to lock active download targets (H-05)
	lockedRefs := s.activeLockedRefs(r.Context(), body.Backend)

	job, snap, err := s.scanner.RunScan(r.Context(), be, rs, scanner.StartOptions{
		SourceID:        body.SourceID,
		RootRef:         body.RootRef,
		TimeBudgetSec:   body.TimeBudgetSec,
		MaxDirs:         body.MaxDirs,
		MaxItems:        body.MaxItems,
		ComputeLocalSHA: body.ComputeLocalSHA,
		LockedDirRefs:   lockedRefs,
	}, body.ResumeJobID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "SCAN_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "snapshot": snap})
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.ListSnapshots(30)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, ok, err := s.store.GetSnapshot(r.PathValue("id"), true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "快照不存在")
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleHandoffInbox(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.ListHandoffConsumed(100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleHandoffPoll(w http.ResponseWriter, r *http.Request) {
	consumed, err := s.reconcileHandoffOnce(r.Context(), true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "HANDOFF_POLL_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"consumed": consumed, "count": len(consumed)})
}

func (s *Server) handleHandoffWebhook(w http.ResponseWriter, r *http.Request) {
	// H-06: Verify X-Webhook-Secret first, never trust body directly; trigger cursor poll.
	sec := r.Header.Get("X-Webhook-Secret")
	if !s.handoff.VerifyWebhookSecret(sec) {
		writeErr(w, http.StatusUnauthorized, "INVALID_WEBHOOK_SECRET", "Webhook 签名校验失败")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		_, _ = s.reconcileHandoffOnce(ctx, true)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true})
}

func (s *Server) handleLoomStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.handoff.FetchLoomStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"connected": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"connected": st != nil, "status": st})
}

// reconcileHandoffOnce is the single handoff processing path (H-02, H-03, H-04, H-07):
// polls new manifests, verifies schema & summary, and — subject to the link
// OnNotifyMode policy — scans the output and builds a draft Plan. force=true
// (manual poll / webhook) always scans; background/link-triggered runs scan
// only in auto_preview/auto_safe mode and merely queue the manifest otherwise.
// In auto_safe mode with AllowAutoExecute, a plan that CanAutoExecute approves
// passes is executed immediately. Retryable failures (error/stale) are
// re-offered by the next poll via their stored ManifestJS.
func (s *Server) reconcileHandoffOnce(ctx context.Context, force bool) ([]storage.HandoffConsumed, error) {
	pending, err := s.handoff.PollPendingManifests(ctx)
	if err != nil {
		return nil, err
	}
	cfg := s.loadHandoffConfig()
	appSt := s.loadAppSettings()
	linkCfg := s.loadLoomLinkConfig()
	mode := linkCfg.OnNotifyMode
	scanAllowed := force || mode == "auto_preview" || mode == "auto_safe"
	var results []storage.HandoffConsumed

	for _, m := range pending {
		if st, exists := s.store.HandoffConsumedStatus(m.ManifestID); exists && st == "queued" && !scanAllowed {
			continue
		}
		rec := s.processHandoffManifest(ctx, m, cfg, appSt, linkCfg, scanAllowed)
		if rec != nil {
			results = append(results, *rec)
		}
	}
	return results, nil
}

// processHandoffManifest handles one manifest end to end and persists its
// consumed record. It returns nil when the manifest stays queued with no
// state change worth reporting to the caller.
func (s *Server) processHandoffManifest(ctx context.Context, m handoff.Manifest, cfg handoff.Config, appSt AppSettings, linkCfg LoomLinkConfig, scanAllowed bool) *storage.HandoffConsumed {
	rawJS, _ := json.Marshal(m)
	rec := storage.HandoffConsumed{
		ManifestID: m.ManifestID,
		Backend:    m.Backend,
		OutputRef:  m.Output.Ref,
		ManifestJS: string(rawJS),
	}
	save := func() *storage.HandoffConsumed {
		rec.LoomTaskID = m.TaskID
		rec.Title = m.Source.Name
		rec.ErrorMessage = rec.Detail
		_ = s.store.SaveHandoffConsumed(rec)
		return &rec
	}
	if err := handoff.ValidateManifest(m); err != nil {
		rec.Status = "ignored"
		rec.Detail = err.Error()
		return save()
	}

	rootRef := ""
	libRoot := appSt.LocalLibraryRoot
	if m.Backend == "local" {
		resolved, err := handoff.ResolveLocalRef(m.Output.Ref, cfg.MediaRoot, cfg.WorkDir)
		if err != nil {
			rec.Status = "ignored"
			rec.Detail = err.Error()
			return save()
		}
		// H-02: Verify existence & summary match before scanning
		ok, why := handoff.VerifyLocalSummary(resolved, m.Summary)
		if !ok {
			rec.Status = "stale"
			rec.Detail = why
			return save()
		}
		rootRef = resolved
	} else {
		if m.Output.CID == nil || *m.Output.CID == "" {
			rec.Status = "stale"
			rec.Detail = "missing output.cid for p115 handoff"
			return save()
		}
		rootRef = *m.Output.CID
		libRoot = appSt.P115LibraryRootCID
	}

	// queue_only policy: record into the inbox without any cloud/local scanning.
	// Re-offered automatically once the mode becomes auto_preview/auto_safe.
	if !scanAllowed {
		rec.Status = "queued"
		rec.Detail = "已入队待整理（未自动扫描建计划）"
		return save()
	}

	be, err := s.backendFor(m.Backend)
	if err != nil {
		rec.Status = "error"
		rec.Detail = err.Error()
		return save()
	}

	// Per-manifest budget so one large archive cannot starve the rest of the batch.
	mctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	rs, _, _ := s.currentRuleSet()
	opts := scanner.StartOptions{
		RootRef:         rootRef,
		TimeBudgetSec:   45,
		MaxDirs:         80,
		MaxItems:        1500,
		ComputeLocalSHA: m.Backend == "local",
	}
	job, snap, err := s.scanner.RunScan(mctx, be, rs, opts, "")
	// Resume past truncation (dirs/items/time) instead of planning on a partial
	// snapshot: a truncated scan silently covering only part of a large archive
	// produced incomplete plans that looked successful.
	for pass := 0; err == nil && job.Truncated && pass < 30; pass++ {
		opts.MaxItems = 1500 * (pass + 2)
		opts.MaxDirs = 80 * (pass + 2)
		job, snap, err = s.scanner.RunScan(mctx, be, rs, opts, job.ID)
	}
	if err != nil {
		rec.Status = "error"
		rec.Detail = "scan failed: " + err.Error()
		return save()
	}
	if !snap.Complete {
		rec.Status = "error"
		rec.Detail = fmt.Sprintf("scan_truncated: %s（扫描未完整，未建计划，将在下次同步重试）", job.TruncateReason)
		return save()
	}

	built, autoSafe, _, err := s.buildLivePlan(mctx, snap, libRoot, nil)
	if err != nil {
		rec.Status = "error"
		rec.Detail = "build plan failed: " + err.Error()
		return save()
	}
	plan := built.Plan
	rec.PlanID = plan.ID

	// auto_safe: execute immediately when the standing opt-in allows it and the
	// plan contains only auto-safe operations. This is the one place link-driven
	// execution happens now (previously a second scanner/planner path in the
	// link notify handler duplicated this work).
	if linkCfg.OnNotifyMode == "auto_safe" && linkCfg.AllowAutoExecute && autoSafe && len(plan.Operations) > 0 {
		plan.Status = "approved"
		plan.ApprovedBy = "loom_link_auto_safe"
		plan.ApprovedAt = id.NowUTC()
		if err := s.store.SavePlan(plan); err != nil {
			rec.Status = "error"
			rec.Detail = "save plan failed: " + err.Error()
			return save()
		}
		if be2, err := s.backendFor(plan.Backend); err == nil {
			execCtx, execCancel := context.WithTimeout(context.Background(), 10*time.Minute)
			_, execErr := s.exec.Execute(execCtx, plan, be2)
			execCancel()
			if execErr == nil {
				rec.Status = "accepted"
				rec.Detail = "已按 auto_safe 自动执行整理"
				if taskID, perr := strconv.ParseInt(strings.TrimSpace(m.TaskID), 10, 64); perr == nil && taskID > 0 {
					_ = s.saveLoomTaskState(fmt.Sprintf("%d", taskID), loomTaskSortState{SortStatus: "sorted", LastPlanID: plan.ID})
					s.notifyLoomTaskSorted(taskID, plan.ID)
				}
				s.bus.Publish("handoff.consumed", rec)
				return save()
			}
			rec.Detail = "自动执行失败，计划已生成待人工确认：" + execErr.Error()
		} else {
			rec.Detail = "自动执行失败（后端不可用），计划已生成待人工确认：" + err.Error()
		}
		rec.Status = "accepted"
		_ = s.store.SavePlan(plan)
		return save()
	}

	// H-03 default: draft Plan for review only.
	plan.Status = "draft"
	if err := s.store.SavePlan(plan); err != nil {
		rec.Status = "error"
		rec.Detail = "save plan failed: " + err.Error()
		return save()
	}
	rec.Status = "accepted"
	rec.Detail = "已生成待审阅计划草稿"
	s.bus.Publish("handoff.consumed", rec)
	return save()
}

func (s *Server) handoffReconcileLoop() {
	for {
		cfg := s.loadHandoffConfig()
		interval := time.Duration(cfg.PollMinutes) * time.Minute
		if interval < time.Minute {
			interval = 10 * time.Minute
		}
		select {
		case <-s.stopCh:
			return
		case <-time.After(interval):
		}
		cfg = s.loadHandoffConfig()
		if !cfg.Enabled {
			continue
		}
		_, _ = s.reconcileHandoffOnce(context.Background(), false)
	}
}

func (s *Server) handleLegacyImport(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "READ_ERROR", err.Error())
		return
	}
	rs, ruleRec, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}
	report, err := handoff.ImportLegacyExport(raw, rs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "LEGACY_IMPORT_ERROR", err.Error())
		return
	}
	newYAML, err := report.RuleSet.MarshalYAML()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "YAML_ERROR", err.Error())
		return
	}
	savedVer, err := s.store.CreateRuleSetVersion(ruleRec.Version, "import", "从 Loom v1 旧整理配置导入", newYAML)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	if report.FoldingConfig != nil {
		_ = s.store.SetJSON("folding_defaults", report.FoldingConfig)
	}
	s.logEvent("info", "migration", "已完成 Loom 旧整理导出数据导入")
	writeJSON(w, http.StatusOK, map[string]any{
		"ruleset_version": savedVer.Version,
		"report":          report,
	})
}
