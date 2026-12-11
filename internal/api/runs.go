package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/zaiwuli/loom-sorter/internal/rollback"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func (s *Server) handleExecutePlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	plan, ok, err := s.store.GetPlan(planID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "计划不存在")
		return
	}
	if plan.Status != "approved" {
		writeErr(w, http.StatusPreconditionRequired, "PLAN_NOT_APPROVED", "必须先审阅并审批通过后才能执行 (S-SAF-01)")
		return
	}
	be, err := s.backendFor(plan.Backend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "后端未就绪")
		return
	}

	// Optional sync execution for deterministic API tests (`?sync=1`)
	if r.URL.Query().Get("sync") == "1" {
		run, err := s.exec.Execute(r.Context(), plan, be)
		if err != nil {
			writeErr(w, http.StatusConflict, "EXECUTE_FAILED", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"run": run})
		return
	}

	go func() {
		_, _ = s.exec.Execute(context.Background(), plan, be)
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "plan_id": plan.ID})
}

func (s *Server) handleListRuns(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.ListRuns(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, ok, err := s.store.GetRun(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "RUN_NOT_FOUND", "运行记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleGetRunJournal(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	entries, err := s.store.ReadJournal(runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JOURNAL_ERROR", err.Error())
		return
	}
	latest := storage.LatestJournalBySeq(entries)
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "latest_by_seq": latest})
}

func (s *Server) handlePauseRun(w http.ResponseWriter, r *http.Request) {
	ok := s.exec.PauseRun(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok})
}

func (s *Server) handleResumeRun(w http.ResponseWriter, r *http.Request) {
	ok := s.exec.ResumeRun(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok})
}

func (s *Server) handleAbortRun(w http.ResponseWriter, r *http.Request) {
	ok := s.exec.AbortRun(r.PathValue("id"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok})
}

func (s *Server) handleBuildRollbackPlan(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	var body struct {
		SelectedSeqs []int `json:"selected_seqs"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	run, ok, err := s.store.GetRun(runID)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "RUN_NOT_FOUND", "运行记录不存在")
		return
	}
	be, _ := s.backendFor(run.Backend)
	plan, err := rollback.BuildRollbackPlan(r.Context(), s.store, be, runID, body.SelectedSeqs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "ROLLBACK_BUILD_ERROR", err.Error())
		return
	}
	if err := s.store.SavePlan(plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	s.logEvent("info", "rollback", "已生成回滚计划草稿，请前往计划页审阅审批")
	writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
}

func (s *Server) handleListTrash(w http.ResponseWriter, _ *http.Request) {
	st := s.loadAppSettings()
	items := listTrashDirsLocal(st.LocalLibraryRoot)
	writeJSON(w, http.StatusOK, map[string]any{
		"library_root":   st.LocalLibraryRoot,
		"retention_days": st.TrashRetentionDays,
		"items":          items,
	})
}

func (s *Server) handleBuildPurgePlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Backend     string `json:"backend"`
		LibraryRoot string `json:"library_root"`
		TrashRunID  string `json:"trash_run_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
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
	if body.Backend == "p115" {
		writeErr(w, http.StatusNotImplemented, "NOT_SUPPORTED", "p115 回收站永久清理暂未开放，请直接在 115 回收站中手动清理")
		return
	}
	plan, err := rollback.BuildPurgePlan(body.Backend, body.LibraryRoot, body.TrashRunID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PURGE_PLAN_ERROR", err.Error())
		return
	}
	if err := s.store.SavePlan(plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
}
