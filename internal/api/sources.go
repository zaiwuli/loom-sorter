package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/handoff"
	"github.com/zaiwuli/loom-sorter/internal/planner"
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
	if src.Backend != "local" && src.Backend != "p115" {
		writeErr(w, http.StatusBadRequest, "INVALID_BACKEND", "backend 必须为 local 或 p115")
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

	// Pull Loom active_offline_cids to lock active download targets (H-05)
	lockedRefs := map[string]bool{}
	if body.Backend == "p115" {
		if st, err := s.handoff.FetchLoomStatus(r.Context()); err == nil && st != nil {
			for _, cid := range st.P115.ActiveOfflineCIDs {
				lockedRefs[cid] = true
			}
		}
	}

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
	consumed, err := s.reconcileHandoffOnce(r.Context())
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
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = s.reconcileHandoffOnce(ctx)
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

// reconcileHandoffOnce implements H-02, H-03, H-04, H-07:
// polls new manifests, verifies schema & summary, scans output, generates draft Plan ONLY (no auto-write unless S-SAF-06).
func (s *Server) reconcileHandoffOnce(ctx context.Context) ([]storage.HandoffConsumed, error) {
	pending, err := s.handoff.PollPendingManifests(ctx)
	if err != nil {
		return nil, err
	}
	cfg := s.loadHandoffConfig()
	appSt := s.loadAppSettings()
	rs, ruleRec, _ := s.currentRuleSet()
	var results []storage.HandoffConsumed

	for _, m := range pending {
		rawJS, _ := json.Marshal(m)
		rec := storage.HandoffConsumed{
			ManifestID: m.ManifestID,
			Backend:    m.Backend,
			OutputRef:  m.Output.Ref,
			ManifestJS: string(rawJS),
		}
		if err := handoff.ValidateManifest(m); err != nil {
			rec.Status = "ignored"
			rec.Detail = err.Error()
			_ = s.store.SaveHandoffConsumed(rec)
			results = append(results, rec)
			continue
		}

		rootRef := ""
		libRoot := appSt.LocalLibraryRoot
		if m.Backend == "local" {
			resolved, err := handoff.ResolveLocalRef(m.Output.Ref, cfg.MediaRoot, cfg.WorkDir)
			if err != nil {
				rec.Status = "ignored"
				rec.Detail = err.Error()
				_ = s.store.SaveHandoffConsumed(rec)
				results = append(results, rec)
				continue
			}
			// H-02: Verify existence & summary match before scanning
			ok, why := handoff.VerifyLocalSummary(resolved, m.Summary)
			if !ok {
				rec.Status = "stale"
				rec.Detail = why
				_ = s.store.SaveHandoffConsumed(rec)
				results = append(results, rec)
				continue
			}
			rootRef = resolved
		} else {
			if m.Output.CID == nil || *m.Output.CID == "" {
				rec.Status = "stale"
				rec.Detail = "missing output.cid for p115 handoff"
				_ = s.store.SaveHandoffConsumed(rec)
				results = append(results, rec)
				continue
			}
			rootRef = *m.Output.CID
			libRoot = appSt.P115LibraryRootCID
		}

		be, err := s.backendFor(m.Backend)
		if err != nil {
			rec.Status = "error"
			rec.Detail = err.Error()
			_ = s.store.SaveHandoffConsumed(rec)
			results = append(results, rec)
			continue
		}

		_, snap, err := s.scanner.RunScan(ctx, be, rs, scanner.StartOptions{
			RootRef:         rootRef,
			TimeBudgetSec:   45,
			MaxDirs:         80,
			MaxItems:        1500,
			ComputeLocalSHA: m.Backend == "local",
		}, "")
		if err != nil {
			rec.Status = "error"
			rec.Detail = "scan failed: " + err.Error()
			_ = s.store.SaveHandoffConsumed(rec)
			results = append(results, rec)
			continue
		}

		// H-03: Handoff only builds a draft Plan for review
		libIdx, _ := s.store.FindLibraryDuplicates(m.Backend, libRoot)
		analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{LibraryIndex: libIdx})
		built := planner.BuildPlan(planner.BuildInput{
			LibraryRoot:    libRoot,
			Snapshot:       snap,
			RuleSet:        rs,
			RuleSetVersion: ruleRec.Version,
			Analysis:       analysis,
		})
		if err := s.store.SavePlan(built.Plan); err != nil {
			rec.Status = "error"
			rec.Detail = "save plan failed: " + err.Error()
		} else {
			rec.Status = "accepted"
			rec.PlanID = built.Plan.ID
			rec.Detail = "已生成待审阅计划草稿"
			s.bus.Publish("handoff.consumed", rec)
		}
		_ = s.store.SaveHandoffConsumed(rec)
		results = append(results, rec)
	}
	return results, nil
}

func (s *Server) handoffReconcileLoop() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			cfg := s.loadHandoffConfig()
			if !cfg.Enabled {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			_, _ = s.reconcileHandoffOnce(ctx)
			cancel()
		}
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
