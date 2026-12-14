package rules

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSafeFileExtAndPipeline(t *testing.T) {
	stemDir, extDir := SafeFileExt("www.example.com", true)
	if stemDir != "www.example.com" || extDir != "" {
		t.Fatalf("dir should have empty ext: got stem=%q ext=%q", stemDir, extDir)
	}
	_, extLong := SafeFileExt("title.toolongext", false)
	if extLong != "" {
		t.Fatalf("expected empty ext for >6 chars, got %q", extLong)
	}
	_, extCN := SafeFileExt("标题.中文", false)
	if extCN != "" {
		t.Fatalf("expected empty ext for non-ascii ext, got %q", extCN)
	}

	rs, err := ParseYAML(DefaultRuleSetYAML())
	if err != nil {
		t.Fatalf("parse default ruleset: %v", err)
	}

	// Iterative URL + [email protected] + emoji + prefix strip + prepend date
	raw := "[email protected]@ https://promo.vip/ 🔥新片推荐 2024-05-01 测试作品.mp4"
	got, steps := ApplyNamePipeline(raw, false, DateFact{Present: true, Year: 2024, Month: 5, Day: 1, Source: "self"}, "auto", rs.NamePipeline)
	if strings.Contains(got, "email") || strings.Contains(got, "promo.vip") || strings.Contains(got, "🔥") || strings.Contains(got, "新片推荐") {
		t.Fatalf("pipeline did not strip noise: %q", got)
	}
	if !strings.HasPrefix(got, "2024-05-01 ") || !strings.HasSuffix(got, ".mp4") {
		t.Fatalf("unexpected cleaned name: %q", got)
	}
	if len(steps) == 0 {
		t.Fatalf("expected pipeline steps for UI preview")
	}

	// Preserve MM-DD when year is absent (S-RUL-05)
	mmddName := "05-12 精选片段.mp4"
	gotMMDD, _ := ApplyNamePipeline(mmddName, false, DateFact{Present: true, Month: 5, Day: 12, Source: "self"}, "auto", rs.NamePipeline)
	if !strings.Contains(gotMMDD, "05-12") {
		t.Fatalf("must preserve MM-DD when year is missing: got %q", gotMMDD)
	}

	// 200-byte UTF-8 truncation preserving anchors & valid UTF-8
	longTitle := strings.Repeat("中文标题内容测试", 30) + " S01E02 (2024) 1080p"
	trunc := TruncateUTF8WithAnchors(longTitle, ".mkv", 200)
	if len(trunc+".mkv") > 200 {
		t.Fatalf("truncated length %d exceeds 200 bytes", len(trunc+".mkv"))
	}
	if !utf8.ValidString(trunc) {
		t.Fatalf("truncated string broke UTF-8 boundary")
	}
	if !strings.Contains(trunc, "S01E02") || !strings.Contains(trunc, "1080p") {
		t.Fatalf("anchors lost in truncation: %q", trunc)
	}
}

func TestEngineUnlessAmbiguousAndPatch(t *testing.T) {
	yamlBody := `schema: sorter.rules/v1
version: 1
defaults:
  conflict: skip
  dir_conflict: merge_into
  max_depth: 6
rules:
  - id: leak-generic
    tier: explicit
    priority: 100
    match:
      all:
        - name_contains_any: ['自拍']
    unless:
      - fact: date.strong_scene_tag
    action:
      type: move
      target: '私拍/其他'
  - id: strong-date
    tier: pattern
    priority: 200
    match:
      all:
        - fact: date.strong_scene_tag
        - fact: date.has_year
    action:
      type: move
      target: '酒店日期树/{date.y}年/{date.y}-{date.m}'
  - id: tie-a
    tier: pattern
    priority: 300
    match:
      all:
        - name_contains_any: ['测试']
    action:
      type: move
      target: 'A目录'
  - id: tie-b
    tier: pattern
    priority: 300
    match:
      all:
        - name_contains_any: ['测试']
    action:
      type: move
      target: 'B目录'
  - id: bad-tmpl
    tier: pattern
    priority: 400
    match:
      all:
        - name_contains_any: ['缺年']
    action:
      type: move
      target: '归档/{date.y}年'
`
	rs, err := ParseYAML(yamlBody)
	if err != nil {
		t.Fatalf("parse yaml: %v", err)
	}

	// S-MAT-04: unless prevents generic rule from hijacking strong_scene_tag
	dec := Evaluate(rs, UnitFacts{
		UnitID: "u1", Name: "2024-06-01 酒店自拍.mp4", Kind: "file",
		Date: DateFact{Present: true, Year: 2024, Month: 6, Day: 1, StrongSceneTag: true, Source: "self"},
	})
	if dec.RuleID != "strong-date" || dec.Target != "酒店日期树/2024年/2024-06" {
		t.Fatalf("expected strong-date rule, got rule=%s target=%s", dec.RuleID, dec.Target)
	}

	// S-MAT-02: same tier & priority match emits AMBIGUOUS_RULE warning
	decTie := Evaluate(rs, UnitFacts{UnitID: "u2", Name: "测试视频.mp4", Kind: "file"})
	if decTie.RuleID != "tie-a" {
		t.Fatalf("expected deterministic tie-a first, got %s", decTie.RuleID)
	}
	foundAmb := false
	for _, w := range decTie.Warnings {
		if w == "AMBIGUOUS_RULE" {
			foundAmb = true
		}
	}
	if !foundAmb {
		t.Fatalf("expected AMBIGUOUS_RULE warning, got %v", decTie.Warnings)
	}

	// S-RUL-03: unresolved template variable sets BlockingError
	decUnres := Evaluate(rs, UnitFacts{UnitID: "u3", Name: "缺年视频.mp4", Kind: "file"})
	if !strings.Contains(decUnres.BlockingError, "TEMPLATE_UNRESOLVED") {
		t.Fatalf("expected TEMPLATE_UNRESOLVED, got %q", decUnres.BlockingError)
	}

	// S-EXT-04: RulePatch additive-only & blocks duplicate rule overwrite
	patch := RulePatch{
		AddStripLiterals: []string{"水印词"},
		AddJunkSHA1:      []string{strings.Repeat("a", 40)},
		AddRules:         []Rule{{ID: "tie-a", Tier: "pattern", Priority: 10, Match: &Condition{Fact: "date.present"}, Action: Action{Type: "skip"}}},
	}
	diff := DiffPatch(rs, patch)
	if len(diff) != 3 || !diff[2].Duplicate || diff[2].Valid {
		t.Fatalf("expected tie-a patch marked duplicate & invalid: %+v", diff)
	}
	merged, applied, err := ApplyPatch(rs, patch, nil)
	if err != nil || applied != 2 || len(merged.HashLists["junk_blacklist"]) != 1 {
		t.Fatalf("unexpected patch apply result: applied=%d err=%v", applied, err)
	}
}

func TestDefaultPureGalleryRuleMatchesGalleryBundle(t *testing.T) {
	rs, err := ParseYAML(DefaultRuleSetYAML())
	if err != nil {
		t.Fatalf("parse default rules: %v", err)
	}
	dec := Evaluate(rs, UnitFacts{
		UnitID:     "u-gal",
		Name:       "Vacation Photos",
		Kind:       "dir",
		BundleKind: "gallery",
	})
	if dec.RuleID != "pure-gallery" {
		t.Fatalf("expected pure-gallery rule to match bundle.kind=gallery, got rule=%q action=%q", dec.RuleID, dec.Action)
	}
}

func TestEmptyDirectoryCleanupSetting(t *testing.T) {
	rs, err := ParseYAML(DefaultRuleSetYAML())
	if err != nil {
		t.Fatalf("parse default rules: %v", err)
	}
	u := UnitFacts{UnitID: "empty", Name: "empty", Kind: "dir", EmptyDir: true}

	rs.Defaults.AutoCleanEmptyDirs = false
	if got := NewEvaluator(rs).Evaluate(u); got.Action != "skip" {
		t.Fatalf("disabled empty-directory cleanup action = %q, want skip", got.Action)
	}

	rs.Defaults.AutoCleanEmptyDirs = true
	if got := NewEvaluator(rs).Evaluate(u); got.Action != "rmdir_empty" {
		t.Fatalf("enabled empty-directory cleanup action = %q, want rmdir_empty", got.Action)
	}
}
