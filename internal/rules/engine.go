package rules

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// DuplicateFact identifies a SHA1+size duplicate matched against library or batch.
type DuplicateFact struct {
	Scope      string `json:"scope"` // lib | batch
	MatchedRef string `json:"matched_ref"`
}

// UnitFacts carries all analyzer-derived immutable facts for one organizing unit.
type UnitFacts struct {
	UnitID         string         `json:"unit_id"`
	StableKey      string         `json:"stable_key"`
	Name           string         `json:"name"`
	RelPath        string         `json:"rel_path"`
	ParentName     string         `json:"parent_name"`
	Kind           string         `json:"kind"` // file | dir
	Size           int64          `json:"size"`
	AgeDays        int            `json:"age_days"`
	Depth          int            `json:"depth"`
	SHA1           string         `json:"sha1,omitempty"`
	Ext            string         `json:"ext,omitempty"`
	MediaType      string         `json:"media_type,omitempty"`
	Date           DateFact       `json:"date"`
	SeriesKey      string         `json:"series_key,omitempty"`
	BundleKind     string         `json:"bundle_kind,omitempty"` // bdmv | video_ts | gallery | photo_video_set | collection | sidecar_group
	Duplicate      *DuplicateFact `json:"duplicate,omitempty"`
	IsCollection   bool           `json:"is_collection,omitempty"`
	IsShell        bool           `json:"is_shell,omitempty"`
	EmptyDir       bool           `json:"empty_dir,omitempty"`
	Locked         bool           `json:"locked,omitempty"`
	Protected      bool           `json:"protected,omitempty"`
	Pinned         bool           `json:"pinned,omitempty"`
	FolderPolicy   string         `json:"folder_policy,omitempty"` // KEEP_WHOLE | UNPACK | STAGING
	MemberItemIDs  []string       `json:"member_item_ids,omitempty"`
	SidecarItemIDs []string       `json:"sidecar_item_ids,omitempty"`
}

// TraceEntry explains how a single rule was evaluated for the "Why" drawer (S-UI-RUL).
type TraceEntry struct {
	RuleID     string   `json:"rule_id"`
	Tier       string   `json:"tier"`
	Priority   int      `json:"priority"`
	Matched    bool     `json:"matched"`
	ExcludedBy string   `json:"excluded_by,omitempty"`
	Details    []string `json:"details,omitempty"`
}

// Decision is the pure deterministic output of Rule Engine for one organizing unit.
type Decision struct {
	UnitID         string         `json:"unit_id"`
	StableKey      string         `json:"stable_key"`
	RuleID         string         `json:"rule_id"`
	Tier           string         `json:"tier"`
	Action         string         `json:"action"` // move | rename | group_series | flatten_shell | skip | quarantine | trash | rmdir_empty
	Target         string         `json:"target,omitempty"`
	NameBefore     string         `json:"name_before"`
	NameAfter      string         `json:"name_after"`
	PipelineSteps  []PipelineStep `json:"pipeline_steps,omitempty"`
	ReviewRequired bool           `json:"review_required"`
	AutoSafe       bool           `json:"auto_safe"`
	Locked         bool           `json:"locked"`
	Trace          []TraceEntry   `json:"trace,omitempty"`
	Warnings       []string       `json:"warnings,omitempty"`
	BlockingError  string         `json:"blocking_error,omitempty"`
}

var templateVarRe = regexp.MustCompile(`\{([a-zA-Z0-9_.]+)(?:\|default:([^}]*))?\}`)

// Evaluator prepares immutable rule-set data once so large plans do not sort
// the rules or compile the same regular expressions for every unit.
type Evaluator struct {
	rs      *RuleSet
	ordered []Rule
	regexes map[string]*regexp.Regexp
}

// NewEvaluator builds a reusable evaluator for a rule set.
func NewEvaluator(rs *RuleSet) *Evaluator {
	e := &Evaluator{rs: rs, regexes: make(map[string]*regexp.Regexp)}
	if rs == nil {
		return e
	}
	e.ordered = sortedEnabledRules(rs.Rules)
	for _, r := range e.ordered {
		if r.Match != nil {
			e.compileConditionRegexes(*r.Match)
		}
		for _, c := range r.Unless {
			e.compileConditionRegexes(c)
		}
	}
	return e
}

func (e *Evaluator) compileConditionRegexes(c Condition) {
	for _, pattern := range []string{c.NameRegex, c.ParentNameRegex} {
		if pattern == "" {
			continue
		}
		if _, ok := e.regexes[pattern]; !ok {
			re, err := regexp.Compile(pattern)
			if err == nil {
				e.regexes[pattern] = re
			} else {
				e.regexes[pattern] = nil
			}
		}
	}
	for _, sub := range c.All {
		e.compileConditionRegexes(sub)
	}
	for _, sub := range c.Any {
		e.compileConditionRegexes(sub)
	}
	for _, sub := range c.None {
		e.compileConditionRegexes(sub)
	}
}

// Evaluate runs the pure deterministic rule engine against one UnitFacts.
func Evaluate(rs *RuleSet, u UnitFacts) Decision {
	return NewEvaluator(rs).Evaluate(u)
}

// Evaluate applies the prepared rules to one organizing unit.
func (e *Evaluator) Evaluate(u UnitFacts) Decision {
	rs := e.rs
	dec := Decision{
		UnitID:     u.UnitID,
		StableKey:  u.StableKey,
		NameBefore: u.Name,
		NameAfter:  u.Name,
		Locked:     u.Locked,
	}

	if u.Locked {
		dec.RuleID = "builtin:locked"
		dec.Tier = "guard"
		dec.Action = "skip"
		dec.Trace = []TraceEntry{{RuleID: "builtin:locked", Tier: "guard", Matched: true, Details: []string{"directory is locked (e.g. active offline target)"}}}
		return dec
	}
	if u.FolderPolicy == "STAGING" {
		dec.RuleID = "builtin:folder-staging"
		dec.Tier = "guard"
		dec.Action = "skip"
		dec.ReviewRequired = true
		dec.Trace = []TraceEntry{{RuleID: "builtin:folder-staging", Tier: "guard", Matched: true, Details: []string{"目录已标记为 STAGING 暂存，跳过整理"}}}
		return dec
	}
	if u.Protected || u.Pinned {
		dec.RuleID = "builtin:protected"
		dec.Tier = "guard"
		dec.Action = "skip"
		dec.Trace = []TraceEntry{{RuleID: "builtin:protected", Tier: "guard", Matched: true, Details: []string{"protected or pinned unit"}}}
		return dec
	}
	if u.EmptyDir {
		if !rs.Defaults.AutoCleanEmptyDirs {
			dec.RuleID = "builtin:empty-dir-cleanup-disabled"
			dec.Tier = "guard"
			dec.Action = "skip"
			dec.Trace = []TraceEntry{{RuleID: dec.RuleID, Tier: "guard", Matched: true, Details: []string{"automatic empty-directory cleanup is disabled"}}}
			return dec
		}
		dec.RuleID = "builtin:empty-dir"
		dec.Tier = "junk"
		dec.Action = "rmdir_empty"
		dec.Trace = []TraceEntry{{RuleID: "builtin:empty-dir", Tier: "junk", Matched: true, Details: []string{"recursive empty directory"}}}
		return dec
	}

	var winners []Rule
	var trace []TraceEntry

	for _, r := range e.ordered {
		te := TraceEntry{RuleID: r.ID, Tier: r.Tier, Priority: r.Priority}
		if !matchScope(r.Scope, u) {
			te.Details = append(te.Details, "scope mismatch")
			trace = append(trace, te)
			continue
		}
		matched := true
		if r.Match != nil {
			var det []string
			matched, det = e.evalCondition(*r.Match, u)
			te.Details = append(te.Details, det...)
		} else {
			te.Details = append(te.Details, "fallback catch-all")
		}
		if matched && len(r.Unless) > 0 {
			for i, uCond := range r.Unless {
				uHit, uDet := e.evalCondition(uCond, u)
				if uHit {
					matched = false
					te.ExcludedBy = fmt.Sprintf("unless[%d]", i)
					te.Details = append(te.Details, "excluded by unless: "+strings.Join(uDet, "; "))
					break
				}
			}
		}
		te.Matched = matched
		trace = append(trace, te)
		if matched {
			winners = append(winners, r)
			// Collect same tier + same priority peers to detect AMBIGUOUS_RULE (S-MAT-02), then stop.
			if len(winners) > 0 {
				// Look ahead only while tier and priority equal winners[0]
				continue
			}
		}
		if len(winners) > 0 && (r.Tier != winners[0].Tier || r.Priority != winners[0].Priority) {
			break
		}
	}

	dec.Trace = trace
	if len(winners) == 0 {
		dec.RuleID = "builtin:no-match"
		dec.Tier = "fallback"
		dec.Action = "skip"
		dec.ReviewRequired = true
		return dec
	}

	// Filter winners to only those sharing winners[0].Tier & Priority
	w := winners[0]
	sameRank := 0
	for _, cand := range winners {
		if cand.Tier == w.Tier && cand.Priority == w.Priority {
			sameRank++
		}
	}
	if sameRank > 1 {
		dec.Warnings = append(dec.Warnings, "AMBIGUOUS_RULE")
	}

	dec.RuleID = w.ID
	dec.Tier = w.Tier
	dec.Action = w.Action.Type
	dec.ReviewRequired = w.Action.ReviewRequired
	dec.AutoSafe = w.AutoSafe

	// Name pipeline applies to move / rename / group_series unless keep_name is true.
	if !w.KeepName && (dec.Action == "move" || dec.Action == "rename" || dec.Action == "group_series") {
		after, steps := ApplyNamePipeline(u.Name, u.Kind == "dir", u.Date, rs.Defaults.DatePrefixFormat, rs.NamePipeline)
		dec.NameAfter = after
		dec.PipelineSteps = steps
	}

	// Render target / quarantine subdir templates.
	vars := buildTemplateVars(rs, u, w)
	if w.Action.Type == "quarantine" {
		tmpl := w.Action.Subdir
		if tmpl == "" {
			tmpl = "{quarantine_reason}"
		}
		rendered, unresolved := renderTemplate(tmpl, vars)
		if len(unresolved) > 0 {
			dec.BlockingError = "TEMPLATE_UNRESOLVED: " + strings.Join(unresolved, ",")
		} else {
			dec.Target = path.Clean(".sorter-quarantine/" + strings.TrimPrefix(rendered, "/"))
		}
	} else if w.Action.Target != "" {
		rendered, unresolved := renderTemplate(w.Action.Target, vars)
		if len(unresolved) > 0 {
			dec.BlockingError = "TEMPLATE_UNRESOLVED: " + strings.Join(unresolved, ",")
		} else {
			dec.Target = path.Clean(strings.TrimPrefix(rendered, "/"))
		}
	}

	return dec
}

func sortedEnabledRules(in []Rule) []Rule {
	out := make([]Rule, 0, len(in))
	for _, r := range in {
		if r.IsEnabled() {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := TierOrder[out[i].Tier], TierOrder[out[j].Tier]
		if ti != tj {
			return ti < tj
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		si, sj := ruleSpecificity(out[i]), ruleSpecificity(out[j])
		if si != sj {
			return si > sj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func ruleSpecificity(r Rule) int {
	score := 0
	if r.Match != nil {
		score += conditionCount(*r.Match)
	}
	if r.Scope != nil {
		for _, g := range r.Scope.Include {
			score += strings.Count(g, "/") + 1
		}
	}
	return score
}

func conditionCount(c Condition) int {
	n := 0
	if c.NameRegex != "" {
		n++
	}
	if len(c.NameContainsAny) > 0 {
		n++
	}
	if len(c.NameContainsAll) > 0 {
		n++
	}
	if len(c.ExtIn) > 0 {
		n++
	}
	if len(c.MediaTypeIn) > 0 {
		n++
	}
	if len(c.SizeBetween) == 2 {
		n++
	}
	if len(c.AgeBetween) == 2 {
		n++
	}
	if len(c.DepthBetween) == 2 {
		n++
	}
	if c.PathGlob != "" {
		n++
	}
	if c.ParentNameRegex != "" {
		n++
	}
	if c.Fact != "" {
		n++
	}
	if c.SHA1In != "" {
		n++
	}
	for _, s := range c.All {
		n += conditionCount(s)
	}
	for _, s := range c.Any {
		n += conditionCount(s)
	}
	for _, s := range c.None {
		n += conditionCount(s)
	}
	return n
}

func matchScope(sc *RuleScope, u UnitFacts) bool {
	if sc == nil {
		return true
	}
	if len(sc.DepthBetween) == 2 && (u.Depth < sc.DepthBetween[0] || u.Depth > sc.DepthBetween[1]) {
		return false
	}
	rel := strings.TrimPrefix(strings.ReplaceAll(u.RelPath, "\\", "/"), "/")
	if len(sc.Include) > 0 {
		ok := false
		for _, g := range sc.Include {
			if matchGlob(g, rel) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, g := range sc.Exclude {
		if matchGlob(g, rel) {
			return false
		}
	}
	return true
}

func (e *Evaluator) evalCondition(c Condition, u UnitFacts) (bool, []string) {
	rs := e.rs
	var details []string
	if len(c.All) > 0 {
		for _, sub := range c.All {
			ok, d := e.evalCondition(sub, u)
			details = append(details, d...)
			if !ok {
				return false, details
			}
		}
	}
	if len(c.Any) > 0 {
		anyHit := false
		for _, sub := range c.Any {
			ok, d := e.evalCondition(sub, u)
			details = append(details, d...)
			if ok {
				anyHit = true
				break
			}
		}
		if !anyHit {
			return false, details
		}
	}
	if len(c.None) > 0 {
		for _, sub := range c.None {
			ok, d := e.evalCondition(sub, u)
			if ok {
				details = append(details, "none violated: "+strings.Join(d, ","))
				return false, details
			}
		}
	}

	lowerName := strings.ToLower(u.Name)
	if c.NameRegex != "" {
		re := e.regexes[c.NameRegex]
		if re == nil || !re.MatchString(u.Name) {
			return false, append(details, "name_regex=false")
		}
		details = append(details, "name_regex=true")
	}
	if len(c.NameContainsAny) > 0 {
		hit := ""
		for _, kw := range c.NameContainsAny {
			if kw != "" && strings.Contains(lowerName, strings.ToLower(kw)) {
				hit = kw
				break
			}
		}
		if hit == "" {
			return false, append(details, "name_contains_any=false")
		}
		details = append(details, "name_contains_any="+hit)
	}
	if len(c.NameContainsAll) > 0 {
		for _, kw := range c.NameContainsAll {
			if kw != "" && !strings.Contains(lowerName, strings.ToLower(kw)) {
				return false, append(details, "name_contains_all missing "+kw)
			}
		}
		details = append(details, "name_contains_all=true")
	}
	if len(c.ExtIn) > 0 {
		_, ext := SafeFileExt(u.Name, u.Kind == "dir")
		extL := strings.ToLower(ext)
		hit := false
		for _, e := range c.ExtIn {
			if strings.ToLower(e) == extL && extL != "" {
				hit = true
				break
			}
		}
		if !hit {
			return false, append(details, "ext_in=false")
		}
		details = append(details, "ext_in="+extL)
	}
	if len(c.MediaTypeIn) > 0 {
		hit := false
		for _, mt := range c.MediaTypeIn {
			if strings.EqualFold(mt, u.MediaType) {
				hit = true
				break
			}
		}
		if !hit {
			return false, append(details, "media_type_in=false")
		}
		details = append(details, "media_type="+u.MediaType)
	}
	if len(c.SizeBetween) == 2 {
		if u.Size < c.SizeBetween[0] || u.Size > c.SizeBetween[1] {
			return false, append(details, "size_between=false")
		}
		details = append(details, "size_between=true")
	}
	if len(c.AgeBetween) == 2 {
		if u.AgeDays < c.AgeBetween[0] || u.AgeDays > c.AgeBetween[1] {
			return false, append(details, "age_between=false")
		}
		details = append(details, "age_between=true")
	}
	if len(c.DepthBetween) == 2 {
		if u.Depth < c.DepthBetween[0] || u.Depth > c.DepthBetween[1] {
			return false, append(details, "depth_between=false")
		}
		details = append(details, "depth_between=true")
	}
	if c.PathGlob != "" {
		rel := strings.TrimPrefix(strings.ReplaceAll(u.RelPath, "\\", "/"), "/")
		if !matchGlob(c.PathGlob, rel) {
			return false, append(details, "path_glob=false")
		}
		details = append(details, "path_glob=true")
	}
	if c.ParentNameRegex != "" {
		re := e.regexes[c.ParentNameRegex]
		if re == nil || !re.MatchString(u.ParentName) {
			return false, append(details, "parent_name_regex=false")
		}
		details = append(details, "parent_name_regex=true")
	}
	if c.SHA1In != "" {
		hit := false
		if u.SHA1 != "" {
			for _, h := range rs.HashLists[c.SHA1In] {
				if strings.EqualFold(h, u.SHA1) {
					hit = true
					break
				}
			}
		}
		if !hit {
			return false, append(details, "sha1_in=false")
		}
		details = append(details, "sha1_in="+c.SHA1In)
	}
	if c.Fact != "" {
		ok := evalFact(rs, c.Fact, u)
		if !ok {
			return false, append(details, "fact:"+c.Fact+"=false")
		}
		details = append(details, "fact:"+c.Fact+"=true")
	}
	return true, details
}

func evalFact(rs *RuleSet, expr string, u UnitFacts) bool {
	switch expr {
	case "date.present":
		return u.Date.Present
	case "date.has_year":
		return u.Date.Present && u.Date.Year > 0
	case "date.only_mmdd":
		return u.Date.Present && u.Date.Year == 0 && u.Date.Month > 0 && u.Date.Day > 0
	case "date.year_lt_threshold":
		return rs.Defaults.DeleteBeforeYear > 0 && u.Date.Present && u.Date.Year > 0 && u.Date.Year < rs.Defaults.DeleteBeforeYear
	case "date.strong_scene_tag":
		return u.Date.StrongSceneTag
	case "series.present":
		return u.SeriesKey != ""
	case "duplicate":
		return u.Duplicate != nil
	case "duplicate=lib":
		return u.Duplicate != nil && u.Duplicate.Scope == "lib"
	case "duplicate=batch":
		return u.Duplicate != nil && u.Duplicate.Scope == "batch"
	case "is_collection":
		return u.IsCollection
	case "is_shell":
		return u.IsShell
	case "empty_dir":
		return u.EmptyDir
	default:
		if strings.HasPrefix(expr, "bundle.kind=") {
			return u.BundleKind == strings.TrimPrefix(expr, "bundle.kind=")
		}
		return false
	}
}

func buildTemplateVars(rs *RuleSet, u UnitFacts, r Rule) map[string]string {
	m := map[string]string{
		"series_key":  u.SeriesKey,
		"bundle_kind": u.BundleKind,
		"media_type":  u.MediaType,
		"category":    "",
	}
	if u.Date.Year > 0 {
		m["date.y"] = fmt.Sprintf("%04d", u.Date.Year)
	}
	if u.Date.Month > 0 {
		m["date.m"] = fmt.Sprintf("%02d", u.Date.Month)
	}
	if u.Date.Day > 0 {
		m["date.d"] = fmt.Sprintf("%02d", u.Date.Day)
	}
	if u.Duplicate != nil {
		m["quarantine_reason"] = "重复文件_" + u.Duplicate.Scope
	} else if rs.Defaults.DeleteBeforeYear > 0 && u.Date.Year > 0 && u.Date.Year < rs.Defaults.DeleteBeforeYear {
		m["quarantine_reason"] = fmt.Sprintf("早于%d年", rs.Defaults.DeleteBeforeYear)
	} else {
		m["quarantine_reason"] = "待核验"
	}
	// If rule matched name_contains_any, capture matched keyword as matched_sub
	if r.Match != nil {
		if kw := findFirstMatchedKeyword(*r.Match, u.Name); kw != "" {
			m["matched_sub"] = kw
		}
	}
	return m
}

func findFirstMatchedKeyword(c Condition, name string) string {
	l := strings.ToLower(name)
	for _, kw := range c.NameContainsAny {
		if kw != "" && strings.Contains(l, strings.ToLower(kw)) {
			return kw
		}
	}
	for _, sub := range c.All {
		if kw := findFirstMatchedKeyword(sub, name); kw != "" {
			return kw
		}
	}
	for _, sub := range c.Any {
		if kw := findFirstMatchedKeyword(sub, name); kw != "" {
			return kw
		}
	}
	return ""
}

func renderTemplate(tmpl string, vars map[string]string) (string, []string) {
	var missing []string
	out := templateVarRe.ReplaceAllStringFunc(tmpl, func(tok string) string {
		m := templateVarRe.FindStringSubmatch(tok)
		if len(m) < 2 {
			return tok
		}
		key := m[1]
		hasDefault := strings.Contains(tok, "|default:")
		defVal := ""
		if len(m) >= 3 {
			defVal = m[2]
		}
		if val := strings.TrimSpace(vars[key]); val != "" {
			return val
		}
		if hasDefault {
			return defVal
		}
		missing = append(missing, key)
		return tok
	})
	return out, missing
}

func matchGlob(pattern, rel string) bool {
	if pattern == "**" || pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "/**") {
		prefix := strings.TrimSuffix(pattern, "/**")
		return rel == prefix || strings.HasPrefix(rel, prefix+"/")
	}
	ok, err := path.Match(pattern, rel)
	if err == nil && ok {
		return true
	}
	ok, _ = path.Match(pattern, path.Base(rel))
	return ok
}
