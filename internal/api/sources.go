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
		SourceID:          body.SourceID,
		RootRef:           body.RootRef,
		TimeBudgetSec:     body.TimeBudgetSec,
		MaxDirs:           body.MaxDirs,
		MaxItems:          body.MaxItems,
		MaxLocalHashBytes: s.cfg.EffectiveMaxHashBytesPerPass(),
		ComputeLocalSHA:   body.ComputeLocalSHA,
		LockedDirRefs:     lockedRefs,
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
		// Webhook triggers respect the queue_only policy (force=false); only
		// the explicit manual poll button forces scanning.
		_, _ = s.reconcileHandoffOnce(ctx, false)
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
	// Singleflight: concurrent triggers (background loop, webhook, manual
	// poll, link notify) coalesce into one follow-up round instead of
	// scanning the same manifests in parallel and burning Loom budget.
	if !s.reconcileMu.TryLock() {
		// Order matters: publish force BEFORE again so the running loop can
		// never observe again=true with a stale force=false.
		if force {
			s.reconcileForce.Store(true)
		}
		s.reconcileAgain.Store(true)
		return nil, nil
	}
	defer s.reconcileMu.Unlock()
	var all []storage.HandoffConsumed
	curForce := force
	for {
		results, err := s.reconcileRound(ctx, curForce)
		all = append(all, results...)
		if err != nil {
			// Don't leak coalesce flags from a failed round into the next
			// unrelated trigger.
			s.reconcileAgain.CompareAndSwap(true, false)
			s.reconcileForce.CompareAndSwap(true, false)
			return all, err
		}
		if !s.reconcileAgain.CompareAndSwap(true, false) {
			return all, nil
		}
		// A manual (force) trigger that arrived mid-round must not be
		// downgraded to a background round.
		curForce = s.reconcileForce.Swap(false)
	}
}

func (s *Server) reconcileRound(ctx context.Context, force bool) ([]storage.HandoffConsumed, error) {
	cfg := s.loadHandoffConfig()
	appSt := s.loadAppSettings()
	linkCfg := s.loadLoomLinkConfig()
	mode := linkCfg.OnNotifyMode
	scanAllowed := force || mode == "auto_preview" || mode == "auto_safe"
	// Manual polls (force) never auto-execute; only policy-driven runs do.
	executeAllowed := !force && mode == "auto_safe" && linkCfg.AllowAutoExecute
	var results []storage.HandoffConsumed

	// Re-poll after a full discovery window so a backlog larger than one API
	// fetch window drains within this invocation instead of starving.
	for round := 0; ; round++ {
		pending, err := s.handoff.PollPendingManifests(ctx, force)
		if err != nil {
			return results, err
		}
		for _, m := range pending {
			if st, exists := s.store.HandoffConsumedStatus(m.ManifestID); exists && st == "queued" && !scanAllowed {
				continue
			}
			rec := s.processHandoffManifest(ctx, m, cfg, appSt, linkCfg, scanAllowed, executeAllowed)
			if rec != nil {
				results = append(results, *rec)
			}
		}
		if len(pending) < 5000 || round >= 2 {
			return results, nil
		}
		force = false
	}
}

// processHandoffManifest handles one manifest end to end and persists its
// consumed record. It returns nil when the manifest stays queued with no
// state change worth reporting to the caller.
const handoffMaxAttempts = 5

func (s *Server) processHandoffManifest(ctx context.Context, m handoff.Manifest, cfg handoff.Config, appSt AppSettings, linkCfg LoomLinkConfig, scanAllowed, executeAllowed bool) *storage.HandoffConsumed {
	rawJS, _ := json.Marshal(m)
	rec := storage.HandoffConsumed{
		ManifestID: m.ManifestID,
		Backend:    m.Backend,
		OutputRef:  m.Output.Ref,
		ManifestJS: string(rawJS),
	}
	// Carry forward attempts / resumable scan job from any previous attempt.
	prevAttempts := 0
	if prev, ok := s.store.GetHandoffConsumed(m.ManifestID); ok {
		prevAttempts = prev.Attempts
		rec.Attempts = prev.Attempts
		rec.ScanJobID = prev.ScanJobID
	}
	save := func() *storage.HandoffConsumed {
		rec.LoomTaskID = m.TaskID
		rec.Title = m.Source.Name
		rec.ErrorMessage = rec.Detail
		if err := s.store.SaveHandoffConsumed(rec); err != nil {
			s.logEvent("error", "handoff", fmt.Sprintf("保存交接清单记录失败 (%s): %v", m.ManifestID, err))
		}
		return &rec
	}
	// fail records a retryable failure with attempt counting, exponential
	// backoff, and quarantine (dead-letter) after handoffMaxAttempts.
	fail := func(status, detail string) *storage.HandoffConsumed {
		rec.Attempts = prevAttempts + 1
		if rec.Attempts >= handoffMaxAttempts {
			rec.Status = "quarantined"
			rec.Detail = detail + "（已达最大重试次数，转入隔离不再重试）"
			rec.NextRetryUnix = 0
			s.notifyViaLoomAsync(loomNotifyPayload{
				Event: "manifest_quarantined",
				Level: "warn",
				Title: "毒丸清单已隔离",
				Fields: []loomNotifyField{
					{Label: "任务ID", Value: strings.TrimSpace(m.TaskID), Code: true},
					{Label: "清单ID", Value: m.ManifestID, Code: true},
					{Label: "原因", Value: detail},
				},
				TaskID: func() int64 { id, _ := strconv.ParseInt(strings.TrimSpace(m.TaskID), 10, 64); return id }(),
			})
		} else {
			rec.Status = status
			rec.Detail = detail
			delayMin := int64(1) << min(rec.Attempts, 6)
			if delayMin > 60 {
				delayMin = 60
			}
			rec.NextRetryUnix = time.Now().Unix() + delayMin*60
		}
		return save()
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
			return fail("stale", why)
		}
		rootRef = resolved
	} else {
		if m.Output.CID == nil || *m.Output.CID == "" {
			return fail("stale", "missing output.cid for p115 handoff")
		}
		rootRef = *m.Output.CID
		// Resolve through effectiveLibraryRoot so HTTP-only deployments use
		// the link-cached cloud root instead of the whole-drive "0".
		libRoot, _ = s.effectiveLibraryRoot(m.Backend)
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
		return fail("error", err.Error())
	}

	rs, _, _ := s.currentRuleSet()
	opts := scanner.StartOptions{
		RootRef:           rootRef,
		TimeBudgetSec:     45,
		MaxDirs:           80,
		MaxItems:          1500,
		MaxLocalHashBytes: s.cfg.EffectiveMaxHashBytesPerPass(),
		ComputeLocalSHA:   m.Backend == "local",
		LockedDirRefs:     s.activeLockedRefs(ctx, m.Backend),
	}
	// Resume past truncation (dirs/items/time) instead of planning on a partial
	// snapshot. The scan job ID is persisted on the consumed record, so a
	// retry after a timeout resumes from saved cursor progress instead of
	// restarting (and re-burning Loom budget) from scratch. Each pass is
	// bounded by the scanner's own time budget; there is no total cap here.
	resumeJobID := rec.ScanJobID
	job, snap, err := s.scanner.RunScan(ctx, be, rs, opts, resumeJobID)
	var snapIDs []string
	if snap.ID != "" {
		snapIDs = append(snapIDs, snap.ID)
	}
	for pass := 0; err == nil && job.Truncated && pass < 30; pass++ {
		// Scanner resume only ever *raises* stored caps, so derive each pass's
		// budget from the job's current caps: cross-poll resumes (pass counter
		// reset) still progress instead of spinning at the previous ceiling.
		opts.MaxItems = max(opts.MaxItems, job.MaxItems) + 1500
		opts.MaxDirs = max(opts.MaxDirs, job.MaxDirs) + 80
		job, snap, err = s.scanner.RunScan(ctx, be, rs, opts, job.ID)
		if snap.ID != "" {
			snapIDs = append(snapIDs, snap.ID)
		}
	}
	if job.ID != "" {
		rec.ScanJobID = job.ID
	}
	// Prune intermediate resume snapshots, keeping only the latest (the one
	// the scan job points at) to avoid unbounded snapshot growth.
	for _, sid := range snapIDs {
		if sid != job.SnapshotID && sid != snap.ID {
			_ = s.store.DeleteSnapshot(sid)
		}
	}
	if err != nil {
		return fail("error", "scan failed: "+err.Error())
	}
	if !snap.Complete {
		return fail("error", fmt.Sprintf("scan_truncated: %s（扫描未完整，未建计划，将在下次同步重试并续扫）", job.TruncateReason))
	}

	built, autoSafe, _, err := s.buildLivePlan(ctx, snap, libRoot, nil)
	if err != nil {
		return fail("error", "build plan failed: "+err.Error())
	}
	plan := built.Plan
	rec.PlanID = plan.ID

	// auto_safe: execute immediately when the standing opt-in allows it and the
	// plan contains only auto-safe operations. This is the one place link-driven
	// execution happens now (previously a second scanner/planner path in the
	// link notify handler duplicated this work). Manual (force) polls never
	// auto-execute: they always land as drafts.
	if executeAllowed && autoSafe && len(plan.Operations) > 0 {
		plan.Status = "approved"
		plan.ApprovedBy = "loom_link_auto_safe"
		plan.ApprovedAt = id.NowUTC()
		if err := s.store.SavePlan(plan); err != nil {
			return fail("error", "save plan failed: "+err.Error())
		}
		be2, beErr := s.backendFor(plan.Backend)
		if beErr != nil {
			rec.Status = "partial"
			rec.Detail = "自动执行失败（后端不可用），计划已生成待人工确认：" + beErr.Error()
			s.notifyViaLoomAsync(loomNotifyPayload{
				Event: "auto_safe_backend_unavailable",
				Level: "failed",
				Title: "整理执行失败",
				Fields: []loomNotifyField{
					{Label: "任务名称", Value: m.Source.Name, Code: true},
					{Label: "计划ID", Value: plan.ID, Code: true},
					{Label: "原因", Value: beErr.Error(), Code: true},
				},
				TaskID: func() int64 { id, _ := strconv.ParseInt(strings.TrimSpace(m.TaskID), 10, 64); return id }(),
				PlanID: plan.ID,
			})
			return save()
		}
		taskIDInt, _ := strconv.ParseInt(strings.TrimSpace(m.TaskID), 10, 64)
		notifyAutoSafe := func(level, title, detail string, run storage.RunRecord) {
			fields := []loomNotifyField{
				{Label: "任务名称", Value: m.Source.Name, Code: true},
				{Label: "计划ID", Value: plan.ID, Code: true},
				{Label: "统计", Value: fmt.Sprintf("完成 %d · 跳过 %d · 失败 %d", run.Counters.Applied, run.Counters.Skipped, run.Counters.Failed)},
			}
			if detail != "" {
				fields = append(fields, loomNotifyField{Label: "说明", Value: detail})
			}
			s.notifyViaLoomAsync(loomNotifyPayload{
				Event: "auto_safe_finished", Level: level, Title: title,
				Fields: fields, TaskID: taskIDInt, PlanID: plan.ID, RunID: run.ID,
			})
		}
		execCtx, execCancel := context.WithTimeout(context.Background(), 10*time.Minute)
		run, execErr := s.exec.Execute(execCtx, plan, be2)
		execCancel()
		// Execute returns (run, nil) for partial/aborted runs too — only a
		// clean completed run counts as sorted (and gets reported to Loom).
		if execErr == nil && run.Status == "completed" && run.Counters.Failed == 0 {
			rec.Status = "accepted"
			rec.Detail = "已按 auto_safe 自动执行整理"
			notifyAutoSafe("done", "整理完成", "", run)
			if taskID, perr := strconv.ParseInt(strings.TrimSpace(m.TaskID), 10, 64); perr == nil && taskID > 0 {
				_ = s.saveLoomTaskState(fmt.Sprintf("%d", taskID), loomTaskSortState{SortStatus: "sorted", LastPlanID: plan.ID})
				s.notifyLoomTaskSorted(taskID, plan.ID)
			}
			s.bus.Publish("handoff.consumed", rec)
			return save()
		}
		rec.Status = "partial"
		if execErr != nil {
			rec.Detail = "自动执行失败，计划部分执行待人工确认：" + execErr.Error()
			notifyAutoSafe("failed", "整理执行失败", execErr.Error(), run)
		} else {
			rec.Detail = fmt.Sprintf("自动执行未完全成功（run=%s failed=%d skipped=%d），计划待人工确认", run.Status, run.Counters.Failed, run.Counters.Skipped)
			notifyAutoSafe("warn", "整理部分失败", rec.Detail, run)
		}
		return save()
	}

	// H-03 default: draft Plan for review only.
	plan.Status = "draft"
	if err := s.store.SavePlan(plan); err != nil {
		return fail("error", "save plan failed: "+err.Error())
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
