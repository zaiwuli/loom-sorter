package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// handlePreviewPlan implements zero-request plan preview/recompute on an existing Snapshot (S-DF-02, S-SAF-01).
func (s *Server) handlePreviewPlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SnapshotID  string `json:"snapshot_id"`
		LibraryRoot string `json:"library_root"`
		LineageID   string `json:"lineage_id"`
		Revision    int    `json:"revision"`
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
	rs, ruleRec, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}

	libRoot := strings.TrimSpace(body.LibraryRoot)
	if libRoot == "" {
		libRoot, _ = s.effectiveLibraryRoot(snap.Backend)
	}

	var overrides []storage.PlanOverride
	if body.LineageID != "" {
		overrides, _ = s.store.ListOverrides(body.LineageID)
	}
	pinned, colls := extractOverrideFlags(overrides)

	libIdx, _ := s.store.FindLibraryDuplicates(snap.Backend, libRoot)
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{
		LibraryIndex:   libIdx,
		LockedDirRefs:  s.activeLockedRefs(r.Context(), snap.Backend),
		PinnedKeys:     pinned,
		CollectionKeys: colls,
		FolderPolicies: s.folderPolicyMap(snap.Backend),
	})
	built := planner.BuildPlan(planner.BuildInput{
		LineageID:      body.LineageID,
		Revision:       body.Revision,
		LibraryRoot:    libRoot,
		Snapshot:       snap,
		RuleSet:        rs,
		RuleSetVersion: ruleRec.Version,
		Analysis:       analysis,
		Overrides:      overrides,
	})
	built = s.preflightPlanTargets(r.Context(), built)
	if err := s.store.SavePlan(built.Plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	autoSafe, autoReason := planner.CanAutoExecute(built.Plan, built.Decisions, rs)
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":             built.Plan,
		"decisions":        built.Decisions,
		"auto_safe":        autoSafe,
		"auto_safe_reason": autoReason,
	})
}

func (s *Server) handleFoldDateDirsPlan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SnapshotID  string                     `json:"snapshot_id"`
		LibraryRoot string                     `json:"library_root"`
		Config      planner.FoldDateDirsConfig `json:"config"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	snap, ok, err := s.store.GetSnapshot(body.SnapshotID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "快照不存在")
		return
	}
	libRoot := strings.TrimSpace(body.LibraryRoot)
	if libRoot == "" {
		libRoot, _ = s.effectiveLibraryRoot(snap.Backend)
	}
	plan := planner.BuildFoldDateDirsPlan(snap, libRoot, body.Config, time.Now().UTC())
	plan = s.preflightPlanRecord(r.Context(), plan)
	if err := s.store.SavePlan(plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
}

func (s *Server) handleListPlans(w http.ResponseWriter, _ *http.Request) {
	list, err := s.store.ListPlans(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	p, ok, err := s.store.GetPlan(r.PathValue("id"), true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "计划不存在")
		return
	}
	var decisions []planner.DecisionDetail
	if p.DecisionsJSON != "" {
		_ = json.Unmarshal([]byte(p.DecisionsJSON), &decisions)
	}
	stale, ageMinutes := s.checkSnapshotStale(p.SnapshotID, p.Backend)
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":              p,
		"decisions":         decisions,
		"snapshot_stale":    stale,
		"snapshot_age_mins": ageMinutes,
	})
}

// handleOverridePlan records a manual override bound by stable_key and creates a new draft Plan revision (S-DF-04, S-DM-03).
func (s *Server) handleOverridePlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	curPlan, ok, err := s.store.GetPlan(planID, false)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "计划不存在")
		return
	}
	var body struct {
		StableKey string `json:"stable_key"`
		Field     string `json:"field"` // category | target | name | exclude | pin | collection
		Value     string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if body.StableKey == "" || body.Field == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_OVERRIDE", "stable_key 与 field 不能为空")
		return
	}
	if (body.Field == "target" || body.Field == "category") && body.Value != "" {
		if err := rules.ValidateRelativeTarget(body.Value); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_TARGET", err.Error())
			return
		}
	}
	if _, err := s.store.AddOverride(storage.PlanOverride{
		PlanLineage: curPlan.LineageID,
		StableKey:   body.StableKey,
		Field:       body.Field,
		Value:       body.Value,
		Author:      "user",
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}

	// Recompute cleanly on existing snapshot -> new revision with draft status (S-DM-03)
	snap, ok, err := s.store.GetSnapshot(curPlan.SnapshotID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "关联快照不存在")
		return
	}
	rs, ruleRec, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}
	overrides, _ := s.store.ListOverrides(curPlan.LineageID)
	pinned, colls := extractOverrideFlags(overrides)
	libIdx, _ := s.store.FindLibraryDuplicates(snap.Backend, curPlan.LibraryRoot)
	analysis := analyzer.Analyze(snap, rs, analyzer.AnalyzeOptions{
		LibraryIndex:   libIdx,
		LockedDirRefs:  s.activeLockedRefs(r.Context(), snap.Backend),
		PinnedKeys:     pinned,
		CollectionKeys: colls,
		FolderPolicies: s.folderPolicyMap(snap.Backend),
	})
	built := planner.BuildPlan(planner.BuildInput{
		LineageID:      curPlan.LineageID,
		Revision:       curPlan.Revision + 1,
		LibraryRoot:    curPlan.LibraryRoot,
		Snapshot:       snap,
		RuleSet:        rs,
		RuleSetVersion: ruleRec.Version,
		Analysis:       analysis,
		Overrides:      overrides,
	})
	built = s.preflightPlanTargets(r.Context(), built)
	if err := s.store.SavePlan(built.Plan); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plan": built.Plan, "decisions": built.Decisions})
}

// handleApprovePlan enforces S-CON-02, S-DF-03, S-SAF-03, S-SAF-04, S-SAF-05 before approving a Plan.
func (s *Server) handleApprovePlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	plan, ok, err := s.store.GetPlan(planID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "计划不存在")
		return
	}
	if plan.Status != "draft" {
		writeErr(w, http.StatusConflict, "PLAN_NOT_DRAFT", fmt.Sprintf("计划当前状态为 %s，仅 draft 可审批", plan.Status))
		return
	}
	var body struct {
		ContentHash        string   `json:"content_hash"`
		ConfirmDestructive []string `json:"confirm_destructive"`
		ConfirmLargeBatch  bool     `json:"confirm_large_batch"`
		ConfirmStaleSnap   bool     `json:"confirm_stale_snapshot"`
		ConfirmPurgePhrase string   `json:"confirm_purge_phrase"`
		AddTrashToJunkList bool     `json:"add_trash_to_junk_blacklist"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}

	// S-SAF-03: Strict content_hash binding -> 409 Conflict on mismatch
	if strings.TrimSpace(body.ContentHash) != plan.ContentHash {
		writeErr(w, http.StatusConflict, "CONTENT_HASH_MISMATCH", "计划内容哈希不一致，请刷新预览后重新审批")
		return
	}

	// S-CON-02: Zero blocking conflicts required
	if plan.Stats.BlockingConflicts > 0 {
		writeErr(w, http.StatusConflict, "BLOCKING_CONFLICTS", fmt.Sprintf("存在 %d 项阻塞性冲突，必须全部解决后才能审批", plan.Stats.BlockingConflicts))
		return
	}

	// S-DF-03: Snapshot staleness guard (p115 > 24h, local > 1h)
	if stale, ageMins := s.checkSnapshotStale(plan.SnapshotID, plan.Backend); stale && !body.ConfirmStaleSnap {
		writeErr(w, http.StatusPreconditionRequired, "SNAPSHOT_STALE", fmt.Sprintf("快照已生成 %d 分钟，超过时效阈值，请刷新快照或显式确认继续", ageMins))
		return
	}

	// S-SAF-04: Explicit per-category destructive confirmations
	confirmed := map[string]bool{}
	for _, c := range body.ConfirmDestructive {
		confirmed[c] = true
	}
	needed := []string{}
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

	// S-SAF-04: Purge irreversible confirmation phrase
	if plan.Kind == "purge" && strings.TrimSpace(body.ConfirmPurgePhrase) != "永久删除" && strings.TrimSpace(body.ConfirmPurgePhrase) != "PURGE" {
		writeErr(w, http.StatusPreconditionRequired, "PURGE_PHRASE_REQUIRED", "永久清空回收站必须输入确认短语「永久删除」或「PURGE」")
		return
	}

	// S-SAF-05: Large batch confirmation (> 1000 total ops or > 50 trash ops)
	if (plan.Stats.TotalOps > 1000 || plan.Stats.TrashCount > 50) && !body.ConfirmLargeBatch {
		writeErr(w, http.StatusPreconditionRequired, "LARGE_BATCH_CONFIRM_REQUIRED", fmt.Sprintf("单次计划共 %d 项操作（回收站 %d 项），请勾选大批量二次确认", plan.Stats.TotalOps, plan.Stats.TrashCount))
		return
	}

	// Optional: append confirmed trash SHA1s to junk_blacklist (S-SAF-04)
	if body.AddTrashToJunkList && plan.Stats.TrashCount > 0 {
		var sha1s []string
		for _, op := range plan.Operations {
			if op.OpType == "trash" && len(op.Precondition.SHA1) == 40 {
				sha1s = append(sha1s, op.Precondition.SHA1)
			}
		}
		if len(sha1s) > 0 {
			if rs, curRec, err := s.currentRuleSet(); err == nil {
				if merged, added, err := rules.ApplyPatch(rs, rules.RulePatch{AddJunkSHA1: sha1s}, nil); err == nil && added > 0 {
					if y, err := merged.MarshalYAML(); err == nil {
						_, _ = s.store.CreateRuleSetVersion(curRec.Version, "user", fmt.Sprintf("审批计划 %s 追加 %d 条垃圾 SHA1", plan.ID[:8], added), y)
					}
				}
			}
		}
	}

	now := id.NowUTC()
	if err := s.store.UpdatePlanStatus(plan.ID, "approved", "user", now); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	plan.Status = "approved"
	plan.ApprovedBy = "user"
	plan.ApprovedAt = now
	s.logEvent("info", "plan", fmt.Sprintf("计划 %s (hash %s) 已审批通过", plan.ID[:8], plan.ContentHash[:8]))
	writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
}

// handleRunPlan implements POST /api/v1/plans/{id}/run: validates explicit user confirmations,
// approves the draft plan, and starts execution in one unified call.
func (s *Server) handleRunPlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	plan, ok, err := s.store.GetPlan(planID, true)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "草稿不存在")
		return
	}
	if plan.Status != "draft" && plan.Status != "approved" {
		writeErr(w, http.StatusConflict, "PLAN_NOT_RUNNABLE", fmt.Sprintf("当前状态为 %s，无法执行", plan.Status))
		return
	}
	var body struct {
		ContentHash        string   `json:"content_hash"`
		ConfirmDestructive []string `json:"confirm_destructive"`
		ConfirmLargeBatch  bool     `json:"confirm_large_batch"`
		ConfirmStaleSnap   bool     `json:"confirm_stale_snapshot"`
		ConfirmPurgePhrase string   `json:"confirm_purge_phrase"`
		AddTrashToJunkList bool     `json:"add_trash_to_junk_blacklist"`
		LoomTaskID         int64    `json:"loom_task_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if strings.TrimSpace(body.ContentHash) != "" && strings.TrimSpace(body.ContentHash) != plan.ContentHash {
		writeErr(w, http.StatusConflict, "CONTENT_HASH_MISMATCH", "草稿内容已变化，请刷新预览后重新确认")
		return
	}
	if plan.Stats.BlockingConflicts > 0 {
		writeErr(w, http.StatusConflict, "BLOCKING_CONFLICTS", fmt.Sprintf("存在 %d 项阻塞冲突，请先处理冲突", plan.Stats.BlockingConflicts))
		return
	}
	if len(plan.Operations) == 0 {
		writeErr(w, http.StatusBadRequest, "NO_OPERATIONS", "当前草稿没有需要执行的整理操作")
		return
	}

	confirmed := map[string]bool{}
	for _, c := range body.ConfirmDestructive {
		confirmed[c] = true
	}
	var missing []string
	if plan.Stats.TrashCount > 0 && !confirmed["trash"] {
		missing = append(missing, "trash")
	}
	if plan.Stats.QuarantineCount > 0 && !confirmed["quarantine"] {
		missing = append(missing, "quarantine")
	}
	if plan.Stats.MergeCount > 0 && !confirmed["merge_into"] {
		missing = append(missing, "merge_into")
	}
	if plan.Stats.RmdirEmptyCount > 0 && !confirmed["rmdir_empty"] {
		missing = append(missing, "rmdir_empty")
	}
	if (plan.Stats.TotalOps > 500 || plan.Stats.TrashCount > 50) && !body.ConfirmLargeBatch {
		missing = append(missing, "large_batch")
	}
	if stale, _ := s.checkSnapshotStale(plan.SnapshotID, plan.Backend); stale && !body.ConfirmStaleSnap {
		missing = append(missing, "stale_snapshot")
	}
	if plan.Kind == "purge" && strings.TrimSpace(body.ConfirmPurgePhrase) != "永久删除" && strings.TrimSpace(body.ConfirmPurgePhrase) != "PURGE" {
		missing = append(missing, "purge_phrase")
	}
	if len(missing) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":                 "CONFIRMATION_REQUIRED",
			"message":               "请勾选全部必需的安全确认项后再开始整理",
			"missing_confirmations": missing,
		})
		return
	}

	be, err := s.backendFor(plan.Backend)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error(), "对应存储后端尚未就绪")
		return
	}

	if body.AddTrashToJunkList && plan.Stats.TrashCount > 0 {
		var sha1s []string
		for _, op := range plan.Operations {
			if op.OpType == "trash" && len(op.Precondition.SHA1) == 40 {
				sha1s = append(sha1s, op.Precondition.SHA1)
			}
		}
		if len(sha1s) > 0 {
			if rs, curRec, err := s.currentRuleSet(); err == nil {
				if merged, added, err := rules.ApplyPatch(rs, rules.RulePatch{AddJunkSHA1: sha1s}, nil); err == nil && added > 0 {
					if y, err := merged.MarshalYAML(); err == nil {
						_, _ = s.store.CreateRuleSetVersion(curRec.Version, "user", fmt.Sprintf("执行草稿 %s 追加 %d 条垃圾 SHA1", plan.ID[:8], added), y)
					}
				}
			}
		}
	}

	if plan.Status == "draft" {
		now := id.NowUTC()
		if err := s.store.UpdatePlanStatus(plan.ID, "approved", "user", now); err != nil {
			writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
			return
		}
		plan.Status = "approved"
		plan.ApprovedBy = "user"
		plan.ApprovedAt = now
	}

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

func extractOverrideFlags(overrides []storage.PlanOverride) (pinned, colls map[string]bool) {
	pinned = map[string]bool{}
	colls = map[string]bool{}
	for _, ov := range overrides {
		switch ov.Field {
		case "pin":
			if ov.Value == "true" || ov.Value == "1" {
				pinned[ov.StableKey] = true
			} else {
				delete(pinned, ov.StableKey)
			}
		case "collection":
			if ov.Value == "true" || ov.Value == "1" {
				colls[ov.StableKey] = true
			} else {
				delete(colls, ov.StableKey)
			}
		}
	}
	return pinned, colls
}

func (s *Server) handleDiscardPlan(w http.ResponseWriter, r *http.Request) {
	planID := r.PathValue("id")
	plan, ok, err := s.store.GetPlan(planID, false)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "PLAN_NOT_FOUND", "计划不存在")
		return
	}
	if plan.Status != "draft" {
		writeErr(w, http.StatusConflict, "PLAN_NOT_DRAFT", "仅 draft 状态计划可废弃")
		return
	}
	_ = s.store.UpdatePlanStatus(plan.ID, "discarded", "", "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "discarded"})
}

func (s *Server) checkSnapshotStale(snapshotID, backend string) (bool, int) {
	if snapshotID == "" {
		return false, 0
	}
	snap, ok, err := s.store.GetSnapshot(snapshotID, false)
	if err != nil || !ok {
		return false, 0
	}
	t, err := time.Parse(time.RFC3339Nano, snap.CreatedAt)
	if err != nil {
		return false, 0
	}
	age := time.Since(t)
	mins := int(age.Minutes())
	if backend == "p115" {
		return age > 24*time.Hour, mins
	}
	return age > 1*time.Hour, mins
}
