package rules

import (
	"fmt"
	"strings"
)

// RulePatch represents a non-destructive, additive rule proposal (S-EXT-04).
// Supports shorthand regex strings, literal prefixes, hash blacklist additions, year overrides, and new rules.
type RulePatch struct {
	AddStripRegexes  []string       `json:"add_strip_regexes,omitempty"`
	AddStripLiterals []string       `json:"add_strip_literals,omitempty"`
	AddJunkSHA1      []string       `json:"add_junk_sha1,omitempty"`
	AddYearOverrides []YearOverride `json:"add_year_overrides,omitempty"`
	AddRules         []Rule         `json:"add_rules,omitempty"`
}

// PatchDiffItem describes a single reviewable addition inside a RulePatch (S-UI-RUL-04).
type PatchDiffItem struct {
	Key        string `json:"key"`
	Kind       string `json:"kind"` // strip_regex | strip_literal | junk_sha1 | year_override | rule
	Summary    string `json:"summary"`
	Duplicate  bool   `json:"duplicate"`
	Valid      bool   `json:"valid"`
	Error      string `json:"error,omitempty"`
}

// Diff computes reviewable additive diff items between an existing RuleSet and a RulePatch.
func DiffPatch(rs *RuleSet, p RulePatch) []PatchDiffItem {
	var items []PatchDiffItem

	existingRegex := map[string]bool{}
	existingLit := map[string]bool{}
	for _, op := range rs.NamePipeline {
		if op.Pattern != "" {
			existingRegex[op.Pattern] = true
		}
		for _, lit := range op.Literals {
			existingLit[lit] = true
		}
	}
	existingHash := map[string]bool{}
	for _, h := range rs.HashLists["junk_blacklist"] {
		existingHash[strings.ToUpper(h)] = true
	}
	existingRule := map[string]bool{}
	for _, r := range rs.Rules {
		existingRule[r.ID] = true
	}

	for i, pat := range p.AddStripRegexes {
		err := validateRegex(pat, "patch.strip_regex")
		items = append(items, PatchDiffItem{
			Key:       fmt.Sprintf("regex:%d", i),
			Kind:      "strip_regex",
			Summary:   "新增清洗正则: " + pat,
			Duplicate: existingRegex[pat],
			Valid:     err == nil,
			Error:     errString(err),
		})
	}
	for i, lit := range p.AddStripLiterals {
		items = append(items, PatchDiffItem{
			Key:       fmt.Sprintf("literal:%d", i),
			Kind:      "strip_literal",
			Summary:   "新增清洗前缀词: " + lit,
			Duplicate: existingLit[lit],
			Valid:     strings.TrimSpace(lit) != "",
		})
	}
	for i, h := range p.AddJunkSHA1 {
		hu := strings.ToUpper(strings.TrimSpace(h))
		items = append(items, PatchDiffItem{
			Key:       fmt.Sprintf("sha1:%d", i),
			Kind:      "junk_sha1",
			Summary:   "加入广告 SHA1 黑名单: " + hu,
			Duplicate: existingHash[hu],
			Valid:     len(hu) == 40,
			Error:     boolErr(len(hu) != 40, "SHA1 must be 40 hex chars"),
		})
	}
	for i, yo := range p.AddYearOverrides {
		items = append(items, PatchDiffItem{
			Key:     fmt.Sprintf("year:%d", i),
			Kind:    "year_override",
			Summary: fmt.Sprintf("新增定年覆盖: %s/%s -> %d", yo.Ref, yo.Keyword, yo.Year),
			Valid:   yo.Year >= 1970 && yo.Year <= 2099 && (yo.Ref != "" || yo.Keyword != ""),
		})
	}
	for i, r := range p.AddRules {
		dup := existingRule[r.ID]
		items = append(items, PatchDiffItem{
			Key:       fmt.Sprintf("rule:%d", i),
			Kind:      "rule",
			Summary:   fmt.Sprintf("新增规则 [%s/%d] %s -> %s", r.Tier, r.Priority, r.ID, r.Action.Type),
			Duplicate: dup,
			Valid:     !dup && slugRe.MatchString(r.ID),
			Error:     boolErr(dup, "rule id already exists (overwrite forbidden by S-EXT-04)"),
		})
	}
	return items
}

// ApplyPatch merges only acceptedKeys (or all valid non-duplicate items if acceptedKeys is empty) additively into a copy of rs.
func ApplyPatch(rs *RuleSet, p RulePatch, acceptedKeys map[string]bool) (*RuleSet, int, error) {
	raw, err := rs.MarshalYAML()
	if err != nil {
		return nil, 0, err
	}
	next, err := ParseYAML(raw)
	if err != nil {
		return nil, 0, err
	}
	accept := func(key string) bool {
		if len(acceptedKeys) == 0 {
			return true
		}
		return acceptedKeys[key]
	}

	applied := 0
	for i, pat := range p.AddStripRegexes {
		if !accept(fmt.Sprintf("regex:%d", i)) || validateRegex(pat, "patch") != nil {
			continue
		}
		exists := false
		for _, op := range next.NamePipeline {
			if op.Pattern == pat {
				exists = true
				break
			}
		}
		if !exists {
			next.NamePipeline = append(next.NamePipeline, NameOp{
				ID:      fmt.Sprintf("patch-regex-%d", len(next.NamePipeline)+1),
				Op:      "strip_regex",
				Pattern: pat,
			})
			applied++
		}
	}
	for i, lit := range p.AddStripLiterals {
		if !accept(fmt.Sprintf("literal:%d", i)) || strings.TrimSpace(lit) == "" {
			continue
		}
		added := false
		for idx := range next.NamePipeline {
			if next.NamePipeline[idx].Op == "strip_literals" {
				if !containsStr(next.NamePipeline[idx].Literals, lit) {
					next.NamePipeline[idx].Literals = append(next.NamePipeline[idx].Literals, lit)
					applied++
				}
				added = true
				break
			}
		}
		if !added {
			next.NamePipeline = append(next.NamePipeline, NameOp{
				ID:       "patch-literals",
				Op:       "strip_literals",
				Literals: []string{lit},
			})
			applied++
		}
	}
	if next.HashLists == nil {
		next.HashLists = map[string][]string{}
	}
	for i, h := range p.AddJunkSHA1 {
		hu := strings.ToUpper(strings.TrimSpace(h))
		if !accept(fmt.Sprintf("sha1:%d", i)) || len(hu) != 40 {
			continue
		}
		if !containsStr(next.HashLists["junk_blacklist"], hu) {
			next.HashLists["junk_blacklist"] = append(next.HashLists["junk_blacklist"], hu)
			applied++
		}
	}
	for i, yo := range p.AddYearOverrides {
		if !accept(fmt.Sprintf("year:%d", i)) || yo.Year < 1970 || (yo.Ref == "" && yo.Keyword == "") {
			continue
		}
		next.YearOverrides = append(next.YearOverrides, yo)
		applied++
	}
	for i, r := range p.AddRules {
		if !accept(fmt.Sprintf("rule:%d", i)) {
			continue
		}
		dup := false
		for _, existing := range next.Rules {
			if existing.ID == r.ID {
				dup = true
				break
			}
		}
		if !dup {
			next.Rules = append(next.Rules, r)
			applied++
		}
	}
	if err := next.Validate(); err != nil {
		return nil, 0, err
	}
	return next, applied, nil
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func boolErr(cond bool, msg string) string {
	if cond {
		return msg
	}
	return ""
}
