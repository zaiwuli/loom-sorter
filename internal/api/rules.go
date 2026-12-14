package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func (s *Server) handleGetRules(w http.ResponseWriter, _ *http.Request) {
	rs, rec, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"record":  rec,
		"ruleset": rs,
	})
}

func (s *Server) handleRenderRules(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RuleSet  *rules.RuleSet `json:"ruleset"`
		BodyYAML string         `json:"body_yaml"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	var rs *rules.RuleSet
	var yamlStr string
	var err error
	if body.RuleSet != nil {
		yamlStr, err = body.RuleSet.MarshalYAML()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "RULESET_MARSHAL_ERROR", err.Error())
			return
		}
		rs, err = rules.ParseYAML(yamlStr)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "RULESET_INVALID", err.Error())
			return
		}
	} else {
		rs, err = rules.ParseYAML(body.BodyYAML)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "RULESET_INVALID", err.Error())
			return
		}
		yamlStr, err = rs.MarshalYAML()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "RULESET_MARSHAL_ERROR", err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"body_yaml": yamlStr, "ruleset": rs})
}

func (s *Server) handleSaveRules(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BodyYAML string         `json:"body_yaml"`
		RuleSet  *rules.RuleSet `json:"ruleset"`
		Summary  string         `json:"summary"`
		Author   string         `json:"author"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if strings.TrimSpace(body.BodyYAML) == "" && body.RuleSet != nil {
		yamlStr, err := body.RuleSet.MarshalYAML()
		if err != nil {
			writeErr(w, http.StatusBadRequest, "RULESET_MARSHAL_ERROR", err.Error())
			return
		}
		body.BodyYAML = yamlStr
	}
	parsed, err := rules.ParseYAML(body.BodyYAML)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "RULESET_INVALID", err.Error())
		return
	}
	_, curRec, _ := s.currentRuleSet()
	if body.Author == "" {
		body.Author = "user"
	}
	if body.Summary == "" {
		body.Summary = "更新规则集"
	}
	saved, err := s.store.CreateRuleSetVersion(curRec.Version, body.Author, body.Summary, body.BodyYAML)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	parsed.Version = saved.Version
	s.logEvent("info", "rules", fmt.Sprintf("保存新规则集版本 v%d", saved.Version))
	writeJSON(w, http.StatusOK, map[string]any{"record": saved, "ruleset": parsed})
}

func (s *Server) handleListRuleVersions(w http.ResponseWriter, _ *http.Request) {
	list, err := s.store.ListRuleSetVersions(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleDiffRules(w http.ResponseWriter, r *http.Request) {
	fromV, _ := strconv.Atoi(r.URL.Query().Get("from"))
	toV, _ := strconv.Atoi(r.URL.Query().Get("to"))
	rFrom, ok1, _ := s.store.GetRuleSetVersion(fromV)
	rTo, ok2, _ := s.store.GetRuleSetVersion(toV)
	if !ok1 || !ok2 {
		writeErr(w, http.StatusNotFound, "VERSION_NOT_FOUND", "指定规则版本不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from":      rFrom,
		"to":        rTo,
		"line_diff": simpleLineDiff(rFrom.BodyYAML, rTo.BodyYAML),
	})
}

func (s *Server) handleRestoreRuleVersion(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	target, ok, err := s.store.GetRuleSetVersion(body.Version)
	if err != nil || !ok {
		writeErr(w, http.StatusNotFound, "VERSION_NOT_FOUND", "目标规则版本不存在")
		return
	}
	_, curRec, _ := s.currentRuleSet()
	// S-RUL-04: Restoring creates a new monotonic version copying target's YAML
	saved, err := s.store.CreateRuleSetVersion(curRec.Version, "user", fmt.Sprintf("从 v%d 恢复", body.Version), target.BodyYAML)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	parsed, _ := rules.ParseYAML(saved.BodyYAML)
	writeJSON(w, http.StatusOK, map[string]any{"record": saved, "ruleset": parsed})
}

func (s *Server) handleTestRules(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BodyYAML   string `json:"body_yaml"`
		SampleName string `json:"sample_name"`
		ParentName string `json:"parent_name"`
		IsDir      bool   `json:"is_dir"`
		Size       int64  `json:"size"`
		SHA1       string `json:"sha1"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	var rs *rules.RuleSet
	var err error
	if strings.TrimSpace(body.BodyYAML) != "" {
		rs, err = rules.ParseYAML(body.BodyYAML)
	} else {
		rs, _, err = s.currentRuleSet()
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "RULESET_INVALID", err.Error())
		return
	}

	kind := "file"
	if body.IsDir {
		kind = "dir"
	}
	_, ext := rules.SafeFileExt(body.SampleName, body.IsDir)
	mt := "dir"
	if !body.IsDir {
		mt = rs.MediaTypeForExt(ext)
	}
	df := analyzer.ExtractDateSelf(body.SampleName, rs.StrongSceneTags)
	var ancestors []storage.DirNode
	if body.ParentName != "" {
		ancestors = append(ancestors, storage.DirNode{Name: body.ParentName})
	}
	df = analyzer.ApplyYearOverrides(df, ancestors, body.SampleName, rs.YearOverrides)

	u := rules.UnitFacts{
		UnitID:     "sample",
		StableKey:  "sample:" + body.SampleName,
		Name:       body.SampleName,
		RelPath:    body.SampleName,
		ParentName: body.ParentName,
		Kind:       kind,
		Size:       body.Size,
		Depth:      1,
		SHA1:       strings.ToUpper(body.SHA1),
		Ext:        strings.ToLower(ext),
		MediaType:  mt,
		Date:       df,
		SeriesKey:  analyzer.ExtractSeriesKey(body.SampleName, body.IsDir),
	}
	dec := rules.Evaluate(rs, u)
	writeJSON(w, http.StatusOK, map[string]any{"facts": u, "decision": dec})
}

// handleRuleImpact implements S-UI-RUL-01: zero-request impact estimate on the latest Snapshot before saving.
func (s *Server) handleRuleImpact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BodyYAML   string `json:"body_yaml"`
		SnapshotID string `json:"snapshot_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	candidateRS, err := rules.ParseYAML(body.BodyYAML)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "RULESET_INVALID", err.Error())
		return
	}
	currentRS, _, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}

	var snap storage.Snapshot
	var ok bool
	if body.SnapshotID != "" {
		snap, ok, _ = s.store.GetSnapshot(body.SnapshotID, true)
	} else {
		snap, ok, _ = s.store.LatestSnapshot()
	}
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"has_snapshot": false, "changed_count": 0, "total_units": 0})
		return
	}

	curAnalysis := analyzer.Analyze(snap, currentRS, analyzer.AnalyzeOptions{})
	newAnalysis := analyzer.Analyze(snap, candidateRS, analyzer.AnalyzeOptions{})
	currentEvaluator := rules.NewEvaluator(currentRS)
	candidateEvaluator := rules.NewEvaluator(candidateRS)
	curByKey := map[string]rules.Decision{}
	for _, u := range curAnalysis.Units {
		curByKey[u.StableKey] = currentEvaluator.Evaluate(u)
	}
	changed := 0
	var samples []map[string]any
	for _, u := range newAnalysis.Units {
		nd := candidateEvaluator.Evaluate(u)
		od, exists := curByKey[u.StableKey]
		if !exists || od.Action != nd.Action || od.Target != nd.Target || od.NameAfter != nd.NameAfter || od.RuleID != nd.RuleID {
			changed++
			if len(samples) < 20 {
				samples = append(samples, map[string]any{
					"name":   u.Name,
					"before": map[string]string{"rule": od.RuleID, "action": od.Action, "target": od.Target, "name": od.NameAfter},
					"after":  map[string]string{"rule": nd.RuleID, "action": nd.Action, "target": nd.Target, "name": nd.NameAfter},
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"has_snapshot":  true,
		"snapshot_id":   snap.ID,
		"total_units":   len(newAnalysis.Units),
		"changed_count": changed,
		"samples":       samples,
	})
}

func (s *Server) handleListRulePatches(w http.ResponseWriter, _ *http.Request) {
	list, err := s.store.ListRulePatches(50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	rs, _, _ := s.currentRuleSet()
	enriched := make([]map[string]any, 0, len(list))
	for _, rec := range list {
		var p rules.RulePatch
		_ = json.Unmarshal([]byte(rec.PatchJSON), &p)
		var diff []rules.PatchDiffItem
		if rs != nil {
			diff = rules.DiffPatch(rs, p)
		}
		enriched = append(enriched, map[string]any{"record": rec, "patch": p, "diff": diff})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": enriched})
}

func (s *Server) handleCreateRulePatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string          `json:"source"`
		Patch  rules.RulePatch `json:"patch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if body.Source == "" {
		body.Source = "manual"
	}
	raw, _ := json.Marshal(body.Patch)
	rec := storage.RulePatchRecord{
		ID:        id.NewULID(),
		Source:    body.Source,
		Status:    "pending",
		PatchJSON: string(raw),
		CreatedAt: id.NowUTC(),
	}
	if err := s.store.SaveRulePatch(rec); err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	rs, _, _ := s.currentRuleSet()
	writeJSON(w, http.StatusCreated, map[string]any{"record": rec, "diff": rules.DiffPatch(rs, body.Patch)})
}

func (s *Server) handleApplyRulePatch(w http.ResponseWriter, r *http.Request) {
	patchID := r.PathValue("id")
	var body struct {
		AcceptedKeys []string `json:"accepted_keys"`
		Reject       bool     `json:"reject"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	list, _ := s.store.ListRulePatches(200)
	var target *storage.RulePatchRecord
	for i := range list {
		if list[i].ID == patchID {
			target = &list[i]
			break
		}
	}
	if target == nil {
		writeErr(w, http.StatusNotFound, "PATCH_NOT_FOUND", "RulePatch 不存在")
		return
	}
	if body.Reject {
		target.Status = "rejected"
		target.ResolvedAt = id.NowUTC()
		_ = s.store.SaveRulePatch(*target)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "rejected"})
		return
	}

	var patch rules.RulePatch
	if err := json.Unmarshal([]byte(target.PatchJSON), &patch); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_PATCH", err.Error())
		return
	}
	rs, curRec, err := s.currentRuleSet()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RULESET_ERROR", err.Error())
		return
	}
	acceptSet := map[string]bool{}
	for _, k := range body.AcceptedKeys {
		acceptSet[k] = true
	}
	merged, applied, err := rules.ApplyPatch(rs, patch, acceptSet)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "PATCH_APPLY_ERROR", err.Error())
		return
	}
	yamlOut, _ := merged.MarshalYAML()
	savedVer, err := s.store.CreateRuleSetVersion(curRec.Version, "patch", fmt.Sprintf("合并 RulePatch %s (%d项)", patchID[:8], applied), yamlOut)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "DB_ERROR", err.Error())
		return
	}
	target.Status = "applied"
	target.ResolvedAt = id.NowUTC()
	_ = s.store.SaveRulePatch(*target)
	writeJSON(w, http.StatusOK, map[string]any{"applied": applied, "ruleset_version": savedVer.Version})
}

func simpleLineDiff(a, b string) []map[string]string {
	la := strings.Split(a, "\n")
	lb := strings.Split(b, "\n")
	setA := map[string]bool{}
	setB := map[string]bool{}
	for _, l := range la {
		setA[l] = true
	}
	for _, l := range lb {
		setB[l] = true
	}
	var out []map[string]string
	for _, l := range la {
		if !setB[l] && strings.TrimSpace(l) != "" {
			out = append(out, map[string]string{"op": "-", "line": l})
		}
	}
	for _, l := range lb {
		if !setA[l] && strings.TrimSpace(l) != "" {
			out = append(out, map[string]string{"op": "+", "line": l})
		}
	}
	return out
}
