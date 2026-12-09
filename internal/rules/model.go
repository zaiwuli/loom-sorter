package rules

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const SchemaV1 = "sorter.rules/v1"

var (
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

	TierOrder = map[string]int{
		"guard":      1,
		"junk":       2,
		"quarantine": 3,
		"explicit":   4,
		"pattern":    5,
		"fallback":   6,
	}

	ValidActions = map[string]bool{
		"move":          true,
		"rename":        true,
		"group_series":  true,
		"flatten_shell": true,
		"skip":          true,
		"quarantine":    true,
		"trash":         true,
	}
)

// RuleSet is the root declarative configuration (sorter.rules/v1).
type RuleSet struct {
	Schema          string              `yaml:"schema" json:"schema"`
	Version         int                 `yaml:"version" json:"version"`
	Defaults        DefaultsConfig      `yaml:"defaults" json:"defaults"`
	YearOverrides   []YearOverride      `yaml:"year_overrides,omitempty" json:"year_overrides,omitempty"`
	MediaExtensions map[string][]string `yaml:"media_extensions,omitempty" json:"media_extensions,omitempty"`
	HashLists       map[string][]string `yaml:"hash_lists,omitempty" json:"hash_lists,omitempty"`
	ProtectedDirs   []string            `yaml:"protected_dirs,omitempty" json:"protected_dirs,omitempty"`
	StrongSceneTags []string            `yaml:"strong_scene_tags,omitempty" json:"strong_scene_tags,omitempty"`
	NamePipeline    []NameOp            `yaml:"name_pipeline,omitempty" json:"name_pipeline,omitempty"`
	Rules           []Rule              `yaml:"rules" json:"rules"`
}

type DefaultsConfig struct {
	Conflict           string `yaml:"conflict" json:"conflict"`                           // skip | rename_suffix
	DirConflict        string `yaml:"dir_conflict" json:"dir_conflict"`                   // merge_into | skip
	MaxDepth           int    `yaml:"max_depth" json:"max_depth"`                         // default 6
	CollectionPolicy   string `yaml:"collection_policy" json:"collection_policy"`         // keep_whole | split
	SplitPhotoSet      bool   `yaml:"split_photo_set" json:"split_photo_set"`             // default false
	AutoCleanEmptyDirs bool   `yaml:"auto_clean_empty_dirs" json:"auto_clean_empty_dirs"` // default true
	DatePrefixFormat   string `yaml:"date_prefix_format" json:"date_prefix_format"`       // auto | ym | year | none
	DeleteBeforeYear   int    `yaml:"delete_before_year" json:"delete_before_year"`       // default 2020
	IncludeHidden      bool   `yaml:"include_hidden,omitempty" json:"include_hidden,omitempty"`
	MaxAutoItems       int    `yaml:"max_auto_items,omitempty" json:"max_auto_items,omitempty"` // default 50, max 500
}

type YearOverride struct {
	Ref     string `yaml:"ref,omitempty" json:"ref,omitempty"`         // e.g. cid:123456 or path prefix
	Keyword string `yaml:"keyword,omitempty" json:"keyword,omitempty"` // fallback keyword match
	Label   string `yaml:"label,omitempty" json:"label,omitempty"`
	Year    int    `yaml:"year" json:"year"`
}

type NameOp struct {
	ID                      string   `yaml:"id" json:"id"`
	Op                      string   `yaml:"op" json:"op"`
	Enabled                 *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Pattern                 string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	Repeat                  int      `yaml:"repeat,omitempty" json:"repeat,omitempty"`
	Literals                []string `yaml:"literals,omitempty" json:"literals,omitempty"`
	Format                  string   `yaml:"format,omitempty" json:"format,omitempty"`
	Max                     int      `yaml:"max,omitempty" json:"max,omitempty"`
	KeepAnchors             []string `yaml:"keep_anchors,omitempty" json:"keep_anchors,omitempty"`
	PreserveMMDDWithoutYear bool     `yaml:"preserve_mmdd_without_year,omitempty" json:"preserve_mmdd_without_year,omitempty"`
}

func (n NameOp) IsEnabled() bool {
	return n.Enabled == nil || *n.Enabled
}

type RuleScope struct {
	Include      []string `yaml:"include,omitempty" json:"include,omitempty"`
	Exclude      []string `yaml:"exclude,omitempty" json:"exclude,omitempty"`
	DepthBetween []int    `yaml:"depth_between,omitempty" json:"depth_between,omitempty"`
}

type Condition struct {
	All             []Condition `yaml:"all,omitempty" json:"all,omitempty"`
	Any             []Condition `yaml:"any,omitempty" json:"any,omitempty"`
	None            []Condition `yaml:"none,omitempty" json:"none,omitempty"`
	NameRegex       string      `yaml:"name_regex,omitempty" json:"name_regex,omitempty"`
	NameContainsAny []string    `yaml:"name_contains_any,omitempty" json:"name_contains_any,omitempty"`
	NameContainsAll []string    `yaml:"name_contains_all,omitempty" json:"name_contains_all,omitempty"`
	ExtIn           []string    `yaml:"ext_in,omitempty" json:"ext_in,omitempty"`
	MediaTypeIn     []string    `yaml:"media_type_in,omitempty" json:"media_type_in,omitempty"`
	SizeBetween     []int64     `yaml:"size_between,omitempty" json:"size_between,omitempty"`
	AgeBetween      []int       `yaml:"age_between,omitempty" json:"age_between,omitempty"`
	DepthBetween    []int       `yaml:"depth_between,omitempty" json:"depth_between,omitempty"`
	PathGlob        string      `yaml:"path_glob,omitempty" json:"path_glob,omitempty"`
	ParentNameRegex string      `yaml:"parent_name_regex,omitempty" json:"parent_name_regex,omitempty"`
	Fact            string      `yaml:"fact,omitempty" json:"fact,omitempty"`
	SHA1In          string      `yaml:"sha1_in,omitempty" json:"sha1_in,omitempty"`
}

type Action struct {
	Type           string `yaml:"type" json:"type"` // move | rename | group_series | flatten_shell | skip | quarantine | trash
	Target         string `yaml:"target,omitempty" json:"target,omitempty"`
	Subdir         string `yaml:"subdir,omitempty" json:"subdir,omitempty"`
	ReviewRequired bool   `yaml:"review_required,omitempty" json:"review_required,omitempty"`
}

type Rule struct {
	ID       string      `yaml:"id" json:"id"`
	Tier     string      `yaml:"tier" json:"tier"`
	Priority int         `yaml:"priority" json:"priority"`
	Enabled  *bool       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Scope    *RuleScope  `yaml:"scope,omitempty" json:"scope,omitempty"`
	Match    *Condition  `yaml:"match,omitempty" json:"match,omitempty"`
	Unless   []Condition `yaml:"unless,omitempty" json:"unless,omitempty"`
	Action   Action      `yaml:"action" json:"action"`
	KeepName bool        `yaml:"keep_name,omitempty" json:"keep_name,omitempty"`
	AutoSafe bool        `yaml:"auto_safe,omitempty" json:"auto_safe,omitempty"`
}

func (r Rule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ParseYAML decodes and validates a sorter.rules/v1 YAML (or JSON) document.
func ParseYAML(raw string) (*RuleSet, error) {
	var rs RuleSet
	if err := yaml.Unmarshal([]byte(raw), &rs); err != nil {
		return nil, fmt.Errorf("YAML_PARSE_ERROR: %w", err)
	}
	rs.applyDefaults()
	if err := rs.Validate(); err != nil {
		return nil, err
	}
	return &rs, nil
}

// MarshalYAML serializes the RuleSet to canonical YAML.
func (rs *RuleSet) MarshalYAML() (string, error) {
	b, err := yaml.Marshal(rs)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (rs *RuleSet) applyDefaults() {
	if rs.Schema == "" {
		rs.Schema = SchemaV1
	}
	if rs.Defaults.Conflict == "" {
		rs.Defaults.Conflict = "skip"
	}
	if rs.Defaults.DirConflict == "" {
		rs.Defaults.DirConflict = "merge_into"
	}
	if rs.Defaults.MaxDepth <= 0 {
		rs.Defaults.MaxDepth = 6
	}
	if rs.Defaults.CollectionPolicy == "" {
		rs.Defaults.CollectionPolicy = "keep_whole"
	}
	if rs.Defaults.DatePrefixFormat == "" {
		rs.Defaults.DatePrefixFormat = "auto"
	}
	if rs.Defaults.MaxAutoItems <= 0 {
		rs.Defaults.MaxAutoItems = 50
	}
	if rs.Defaults.MaxAutoItems > 500 {
		rs.Defaults.MaxAutoItems = 500
	}
}

// Validate enforces S-RUL-01, S-RUL-02, tier/action invariants, and regex/depth bounds.
func (rs *RuleSet) Validate() error {
	if rs.Schema != SchemaV1 {
		return fmt.Errorf("UNSUPPORTED_SCHEMA: expected %s, got %q", SchemaV1, rs.Schema)
	}
	if rs.Defaults.Conflict != "skip" && rs.Defaults.Conflict != "rename_suffix" {
		return fmt.Errorf("INVALID_CONFLICT_POLICY: %q (overwrite/replace forbidden by S-CON-01)", rs.Defaults.Conflict)
	}
	if rs.Defaults.DirConflict != "merge_into" && rs.Defaults.DirConflict != "skip" {
		return fmt.Errorf("INVALID_DIR_CONFLICT_POLICY: %q", rs.Defaults.DirConflict)
	}
	for _, op := range rs.NamePipeline {
		if op.Pattern != "" {
			if err := validateRegex(op.Pattern, "name_pipeline."+op.ID); err != nil {
				return err
			}
		}
	}
	seenIDs := make(map[string]struct{}, len(rs.Rules))
	for i, r := range rs.Rules {
		if !slugRe.MatchString(r.ID) {
			return fmt.Errorf("rule[%d]: invalid id %q (must match ^[a-z0-9][a-z0-9-]{0,63}$)", i, r.ID)
		}
		if _, dup := seenIDs[r.ID]; dup {
			return fmt.Errorf("duplicate rule id %q", r.ID)
		}
		seenIDs[r.ID] = struct{}{}

		if _, ok := TierOrder[r.Tier]; !ok {
			return fmt.Errorf("rule %q: invalid tier %q", r.ID, r.Tier)
		}
		if r.Priority < 0 || r.Priority > 9999 {
			return fmt.Errorf("rule %q: priority %d out of range [0, 9999]", r.ID, r.Priority)
		}
		if !ValidActions[r.Action.Type] {
			return fmt.Errorf("rule %q: invalid action type %q", r.ID, r.Action.Type)
		}
		if r.Tier == "guard" && r.Action.Type != "skip" {
			return fmt.Errorf("rule %q: guard tier only allows action=skip", r.ID)
		}
		if r.Action.Target != "" {
			if err := ValidateRelativeTarget(r.Action.Target); err != nil {
				return fmt.Errorf("rule %q target: %w", r.ID, err)
			}
		}
		if r.Action.Subdir != "" {
			if err := ValidateRelativeTarget(r.Action.Subdir); err != nil {
				return fmt.Errorf("rule %q subdir: %w", r.ID, err)
			}
		}
		if r.Tier != "fallback" && r.Match == nil {
			return fmt.Errorf("rule %q: match is required for tier %q", r.ID, r.Tier)
		}
		if r.Match != nil {
			if err := validateCondition(*r.Match, 1, "rule."+r.ID+".match"); err != nil {
				return err
			}
		}
		for j, u := range r.Unless {
			if err := validateCondition(u, 1, fmt.Sprintf("rule.%s.unless[%d]", r.ID, j)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateRelativeTarget enforces S-RUL-02: relative path only, no absolute path, no "..", no NUL.
func ValidateRelativeTarget(target string) error {
	if strings.ContainsRune(target, 0) {
		return errors.New("target contains NUL byte")
	}
	t := strings.ReplaceAll(strings.TrimSpace(target), "\\", "/")
	if t == "" {
		return errors.New("target is empty")
	}
	if strings.HasPrefix(t, "/") || (len(t) >= 2 && t[1] == ':') {
		return fmt.Errorf("target %q must be relative (S-RUL-02)", target)
	}
	for _, seg := range strings.Split(t, "/") {
		if seg == ".." {
			return fmt.Errorf("target %q must not contain '..' (S-RUL-02)", target)
		}
	}
	cleaned := path.Clean(t)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("target %q escapes library root", target)
	}
	return nil
}

func validateRegex(pat, field string) error {
	if len(pat) > 512 {
		return fmt.Errorf("%s: regex exceeds 512 chars (S-RUL-01)", field)
	}
	if _, err := regexp.Compile(pat); err != nil {
		return fmt.Errorf("%s: invalid RE2 regex: %w", field, err)
	}
	return nil
}

func validateCondition(c Condition, depth int, field string) error {
	if depth > 3 {
		return fmt.Errorf("%s: condition nesting exceeds max depth 3", field)
	}
	if c.NameRegex != "" {
		if err := validateRegex(c.NameRegex, field+".name_regex"); err != nil {
			return err
		}
	}
	if c.ParentNameRegex != "" {
		if err := validateRegex(c.ParentNameRegex, field+".parent_name_regex"); err != nil {
			return err
		}
	}
	for i, sub := range c.All {
		if err := validateCondition(sub, depth+1, fmt.Sprintf("%s.all[%d]", field, i)); err != nil {
			return err
		}
	}
	for i, sub := range c.Any {
		if err := validateCondition(sub, depth+1, fmt.Sprintf("%s.any[%d]", field, i)); err != nil {
			return err
		}
	}
	for i, sub := range c.None {
		if err := validateCondition(sub, depth+1, fmt.Sprintf("%s.none[%d]", field, i)); err != nil {
			return err
		}
	}
	return nil
}

// MediaTypeForExt classifies a lowercase extension according to MediaExtensions config.
func (rs *RuleSet) MediaTypeForExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return "other"
	}
	for kind, exts := range rs.MediaExtensions {
		for _, e := range exts {
			if strings.ToLower(e) == ext {
				return kind
			}
		}
	}
	return "other"
}
