package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/external"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func (s *Server) handleExportSnapshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SnapshotID string `json:"snapshot_id"`
		Redaction  string `json:"redaction"` // none | names-hashed | structure-only
		Gzip       bool   `json:"gzip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	snap, ok, err := s.store.GetSnapshot(body.SnapshotID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "快照不存在")
		return
	}
	rs, _, _ := s.currentRuleSet()
	appSt := s.loadAppSettings()
	libRoot := appSt.LocalLibraryRoot
	if snap.Backend == "p115" {
		libRoot = appSt.P115LibraryRootCID
	} else if snap.Backend == "cd2" {
		libRoot = s.loadCD2Settings().LibraryRoot
	}
	libIdx, _ := s.store.FindLibraryDuplicates(snap.Backend, libRoot)
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{LibraryIndex: libIdx})

	data, err := external.ExportSnapshot(snap, rs, analysis, body.Redaction, body.Gzip)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "EXPORT_ERROR", err.Error())
		return
	}
	if body.Gzip {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"snapshot-%s.json.gz\"", snap.ID[:8]))
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleImportTextTree(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024*1024))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "READ_ERROR", err.Error())
		return
	}
	rootRef := strings.TrimSpace(r.URL.Query().Get("root_ref"))
	if rootRef == "" {
		rootRef = "0"
	}
	rs, _, _ := s.currentRuleSet()
	snap, err := external.Parse115ExportTextTree(raw, rootRef, rs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "TEXT_TREE_PARSE_ERROR", err.Error())
		return
	}
	if err := s.store.SaveSnapshot(snap); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshot": snap})
}

func (s *Server) handleImportProposal(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "READ_ERROR", err.Error())
		return
	}
	var peek struct {
		SnapshotID string `json:"snapshot_id"`
	}
	_ = json.Unmarshal(raw, &peek)
	snapID := peek.SnapshotID
	if snapID == "" {
		snapID = strings.TrimSpace(r.URL.Query().Get("snapshot_id"))
	}
	snap, ok, err := s.store.GetSnapshot(snapID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "提案引用的快照不存在")
		return
	}
	appSt := s.loadAppSettings()
	libRoot := appSt.LocalLibraryRoot
	if snap.Backend == "p115" {
		libRoot = appSt.P115LibraryRootCID
	} else if snap.Backend == "cd2" {
		libRoot = s.loadCD2Settings().LibraryRoot
	}
	res, err := external.ImportProposal(raw, snap, libRoot)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PROPOSAL_INVALID", err.Error())
		return
	}
	if err := s.store.SavePlan(res.Plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}

	// Also queue embedded RulePatch if present (S-EXT-04)
	var prop external.PlanProposal
	_ = json.Unmarshal(raw, &prop)
	patchID := ""
	if prop.RulePatch != nil {
		pJS, _ := json.Marshal(prop.RulePatch)
		rec := storage.RulePatchRecord{
			ID:        id.NewULID(),
			Source:    "proposal:" + res.Plan.ID[:8],
			Status:    "pending",
			PatchJSON: string(pJS),
			CreatedAt: id.NowUTC(),
		}
		if err := s.store.SaveRulePatch(rec); err == nil {
			patchID = rec.ID
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":          res.Plan,
		"rejected":      res.Rejected,
		"rule_patch_id": patchID,
	})
}

func (s *Server) handleDecodeLOOM1(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Payload string `json:"payload"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	out, err := external.DecodeLegacyLOOM1(body.Payload)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "LOOM1_DECODE_ERROR", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

func (s *Server) gitClient() (*external.GitClient, error) {
	gc := s.loadGitConfig()
	tok, _ := s.store.Unseal(gc.TokenSealed)
	return external.NewGitClient(gc, tok)
}

func (s *Server) handleGitPushTree(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SnapshotID string `json:"snapshot_id"`
		Redaction  string `json:"redaction"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	snap, ok, err := s.store.GetSnapshot(body.SnapshotID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "快照不存在")
		return
	}
	gc, err := s.gitClient()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "GIT_CONFIG_ERROR", err.Error())
		return
	}
	rs, _, _ := s.currentRuleSet()
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{})
	raw, err := external.ExportSnapshot(snap, rs, analysis, body.Redaction, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "EXPORT_ERROR", err.Error())
		return
	}
	repoPath := path.Join(gc.Cfg.TreesDir, fmt.Sprintf("snapshot-%s.json", snap.ID))
	if err := gc.PutFile(r.Context(), repoPath, "sorter: export snapshot "+snap.ID, raw); err != nil {
		writeErr(w, http.StatusBadGateway, "GIT_PUSH_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": repoPath})
}

func (s *Server) handleGitListPlans(w http.ResponseWriter, r *http.Request) {
	gc, err := s.gitClient()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "GIT_CONFIG_ERROR", err.Error())
		return
	}
	files, err := gc.ListDirFiles(r.Context(), gc.Cfg.PlansDir)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "GIT_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleGitPullPlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RepoPath string `json:"repo_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	gc, err := s.gitClient()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "GIT_CONFIG_ERROR", err.Error())
		return
	}
	raw, sha, err := gc.GetFile(r.Context(), body.RepoPath)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "GIT_GET_FAILED", err.Error())
		return
	}
	var peek struct {
		SnapshotID string `json:"snapshot_id"`
	}
	_ = json.Unmarshal(raw, &peek)
	snap, ok, err := s.store.GetSnapshot(peek.SnapshotID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "远端计划引用的快照不存在")
		return
	}
	appSt := s.loadAppSettings()
	libRoot := appSt.LocalLibraryRoot
	if snap.Backend == "p115" {
		libRoot = appSt.P115LibraryRootCID
	} else if snap.Backend == "cd2" {
		libRoot = s.loadCD2Settings().LibraryRoot
	}
	res, err := external.ImportProposal(raw, snap, libRoot)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PROPOSAL_INVALID", err.Error())
		return
	}
	if err := s.store.SavePlan(res.Plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": res.Plan, "rejected": res.Rejected, "git_sha": sha})
}
