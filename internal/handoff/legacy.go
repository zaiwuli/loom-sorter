package handoff

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/rules"
)

// LegacyExport represents Loom's one-time migration export (loom.legacy-export/v1, H-09).
type LegacyExport struct {
	Schema     string                     `json:"schema"`
	ExportedAt string                     `json:"exported_at"`
	Data       map[string]json.RawMessage `json:"data"`
}

// MigrationItem records one converted or unconverted entry in the migration report (H-09: never silently drop).
type MigrationItem struct {
	SourceKey string `json:"source_key"`
	Status    string `json:"status"` // converted | manual_review | skipped
	Detail    string `json:"detail"`
}

// MigrationReport summarizes converting Loom v1 organizing settings into Sorter v1.
type MigrationReport struct {
	ConvertedCount int             `json:"converted_count"`
	ManualCount    int             `json:"manual_count"`
	Items          []MigrationItem `json:"items"`
	RuleSet        *rules.RuleSet  `json:"ruleset"`
	GitConfig      map[string]any  `json:"git_config,omitempty"`
	FoldingConfig  map[string]any  `json:"folding_config,omitempty"`
}

// ImportLegacyExport converts Loom's legacy-organize-export JSON into a Sorter RuleSet + report (H-09).
func ImportLegacyExport(raw []byte, base *rules.RuleSet) (MigrationReport, error) {
	var exp LegacyExport
	if err := json.Unmarshal(raw, &exp); err != nil {
		return MigrationReport{}, fmt.Errorf("INVALID_LEGACY_EXPORT_JSON: %w", err)
	}
	if exp.Schema != "loom.legacy-export/v1" {
		return MigrationReport{}, fmt.Errorf("UNSUPPORTED_LEGACY_SCHEMA: %q", exp.Schema)
	}

	yamlStr, err := base.MarshalYAML()
	if err != nil {
		return MigrationReport{}, err
	}
	rs, err := rules.ParseYAML(yamlStr)
	if err != nil {
		return MigrationReport{}, err
	}

	report := MigrationReport{RuleSet: rs}

	// 1. junk_sha1_blacklist
	if rawBL, ok := exp.Data["junk_sha1_blacklist"]; ok {
		var list []string
		if err := json.Unmarshal(rawBL, &list); err == nil {
			if rs.HashLists == nil {
				rs.HashLists = map[string][]string{}
			}
			added := 0
			for _, h := range list {
				hu := strings.ToUpper(strings.TrimSpace(h))
				if len(hu) == 40 {
					rs.HashLists["junk_blacklist"] = append(rs.HashLists["junk_blacklist"], hu)
					added++
				}
			}
			report.ConvertedCount += added
			report.Items = append(report.Items, MigrationItem{
				SourceKey: "junk_sha1_blacklist",
				Status:    "converted",
				Detail:    fmt.Sprintf("已导入 %d 条广告 SHA1 黑名单到 hash_lists.junk_blacklist", added),
			})
		} else {
			report.ManualCount++
			report.Items = append(report.Items, MigrationItem{
				SourceKey: "junk_sha1_blacklist",
				Status:    "manual_review",
				Detail:    "格式解析失败，需人工核对: " + err.Error(),
			})
		}
	}

	// 2. archiver_rules
	if rawRules, ok := exp.Data["archiver_rules"]; ok {
		var legacy map[string]any
		if err := json.Unmarshal(rawRules, &legacy); err == nil {
			if y, ok := asInt(legacy["delete_before_year"]); ok && y >= 1980 {
				rs.Defaults.DeleteBeforeYear = y
				report.ConvertedCount++
				report.Items = append(report.Items, MigrationItem{
					SourceKey: "archiver_rules.delete_before_year",
					Status:    "converted",
					Detail:    fmt.Sprintf("旧资源隔离阈值设为 %d 年", y),
				})
			}
			if dpf, ok := legacy["date_prefix_format"].(string); ok && dpf != "" {
				rs.Defaults.DatePrefixFormat = dpf
				report.ConvertedCount++
				report.Items = append(report.Items, MigrationItem{
					SourceKey: "archiver_rules.date_prefix_format",
					Status:    "converted",
					Detail:    "日期前缀格式设为 " + dpf,
				})
			}
			if ovs, ok := legacy["folder_year_overrides"].([]any); ok {
				cnt := 0
				for _, entry := range ovs {
					if m, ok := entry.(map[string]any); ok {
						y, _ := asInt(m["year"])
						cid, _ := m["cid"].(string)
						kw, _ := m["keyword"].(string)
						lbl, _ := m["label"].(string)
						if y >= 1980 && (cid != "" || kw != "") {
							ref := ""
							if cid != "" {
								ref = "cid:" + cid
							}
							rs.YearOverrides = append(rs.YearOverrides, rules.YearOverride{Ref: ref, Keyword: kw, Label: lbl, Year: y})
							cnt++
						}
					}
				}
				report.ConvertedCount += cnt
				report.Items = append(report.Items, MigrationItem{
					SourceKey: "archiver_rules.folder_year_overrides",
					Status:    "converted",
					Detail:    fmt.Sprintf("已转换 %d 条目录定年覆盖", cnt),
				})
			}
			if cats, ok := legacy["categories"].([]any); ok && len(cats) > 0 {
				report.ManualCount += len(cats)
				report.Items = append(report.Items, MigrationItem{
					SourceKey: "archiver_rules.categories",
					Status:    "manual_review",
					Detail:    fmt.Sprintf("检测到 %d 条旧版嵌套分类规则，请在规则编辑器中确认显式 tier/unless 条件后启用", len(cats)),
				})
			}
		}
	}

	// 3. folding_config
	if rawFold, ok := exp.Data["folding_config"]; ok {
		var fold map[string]any
		if err := json.Unmarshal(rawFold, &fold); err == nil {
			report.FoldingConfig = fold
			report.ConvertedCount++
			report.Items = append(report.Items, MigrationItem{
				SourceKey: "folding_config",
				Status:    "converted",
				Detail:    "已导入日期折叠参数（支持 fold_date_dirs 模板）",
			})
		}
	}

	// 4. git_plan_config (secret-free)
	if rawGit, ok := exp.Data["git_plan_config"]; ok {
		var gitCfg map[string]any
		if err := json.Unmarshal(rawGit, &gitCfg); err == nil {
			delete(gitCfg, "token")
			delete(gitCfg, "token_sealed")
			report.GitConfig = gitCfg
			report.ManualCount++
			report.Items = append(report.Items, MigrationItem{
				SourceKey: "git_plan_config",
				Status:    "manual_review",
				Detail:    "已导入 Git 仓库/分支/路径配置；出于安全原因未迁移 Token，请在 Sorter 设置中重新填写 GitHub Token",
			})
		}
	}

	// 5. schedules_config
	if rawSch, ok := exp.Data["schedules_config"]; ok && len(rawSch) > 2 {
		report.ManualCount++
		report.Items = append(report.Items, MigrationItem{
			SourceKey: "schedules_config",
			Status:    "manual_review",
			Detail:    "检测到旧定时整理配置，请在「来源 → 定时来源」中核对 policy=plan_only 或 auto_safe_only 后启用",
		})
	}

	if err := rs.Validate(); err != nil {
		return report, fmt.Errorf("CONVERTED_RULESET_INVALID: %w", err)
	}
	return report, nil
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	default:
		return 0, false
	}
}
