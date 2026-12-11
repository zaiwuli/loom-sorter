package planner

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// FoldDateDirsConfig configures the built-in fold_date_dirs template (§6.3).
type FoldDateDirsConfig struct {
	Mode         string `json:"mode"`          // local | unified
	KeepDays     int    `json:"keep_days"`     // default 7
	ArchiveTitle string `json:"archive_title"` // default "归档日期"
	UnifiedRoot  string `json:"unified_root,omitempty"`
	SourceLabel  string `json:"source_label,omitempty"`
	MultiTarget  bool   `json:"multi_target,omitempty"`
}

// BuildFoldDateDirsPlan generates a standard previewable, reversible Plan folding YYYY-MM-DD directories
// older than today - keep_days into <archive_title>/YYYY年/YYYY-MM/ (§6.3).
func BuildFoldDateDirsPlan(snap storage.Snapshot, libraryRoot string, cfg FoldDateDirsConfig, now time.Time) storage.PlanRecord {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if cfg.KeepDays <= 0 {
		cfg.KeepDays = 7
	}
	if strings.TrimSpace(cfg.ArchiveTitle) == "" {
		cfg.ArchiveTitle = "归档日期"
	}
	if cfg.Mode != "unified" {
		cfg.Mode = "local"
	}
	cutoff := now.UTC().AddDate(0, 0, -cfg.KeepDays)

	var candidates []storage.SnapshotItem
	for _, it := range snap.Items {
		if it.Kind != "dir" || it.Depth != 1 || it.Flags.Protected || it.Flags.Locked {
			continue
		}
		if !analyzer.IsDateShellDir(it.Name) {
			continue
		}
		dt, err := time.Parse("2006-01-02", it.Name)
		if err != nil || !dt.Before(cutoff) {
			continue
		}
		candidates = append(candidates, it)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name < candidates[j].Name })

	var ops []storage.PlanOperation
	mkdirSeq := map[string]int{}
	seq := 0
	for _, d := range candidates {
		parts := strings.Split(d.Name, "-")
		year, ym := parts[0]+"年", parts[0]+"-"+parts[1]
		targetDir := path.Join(cfg.ArchiveTitle, year, ym)
		if cfg.Mode == "unified" && cfg.MultiTarget && cfg.SourceLabel != "" {
			targetDir = path.Join(cfg.ArchiveTitle, cfg.SourceLabel, year, ym)
		}
		if _, exists := mkdirSeq[targetDir]; !exists {
			seq++
			mkdirSeq[targetDir] = seq
			ops = append(ops, storage.PlanOperation{
				Seq:          seq,
				OpType:       "mkdir",
				SrcRef:       storage.BackendRef{Path: libraryRoot},
				DstParentRef: resolveTargetParentRef(snap.Backend, libraryRoot, targetDir),
				DstName:      targetDir,
				Precondition: storage.JournalPre{Exists: true},
				Inverse:      storage.JournalRef{Ref: targetDir, Parent: libraryRoot, Name: path.Base(targetDir)},
				Reversible:   true,
				Wave:         1,
				RuleID:       "template:fold_date_dirs",
				Reason:       fmt.Sprintf("create fold folder %s", targetDir),
			})
		}
		seq++
		ops = append(ops, storage.PlanOperation{
			Seq:          seq,
			OpType:       "move",
			UnitID:       d.ItemID,
			SrcRef:       d.BackendRef,
			DstParentRef: resolveTargetParentRef(snap.Backend, libraryRoot, targetDir),
			DstName:      d.Name,
			Precondition: storage.JournalPre{Exists: true, Mtime: d.Mtime},
			Inverse:      storage.JournalRef{Ref: d.BackendRef.RefString(), Parent: d.BackendRef.ParentCID, Name: d.Name},
			Reversible:   true,
			DependsOn:    []int{mkdirSeq[targetDir]},
			Wave:         1,
			RuleID:       "template:fold_date_dirs",
			Reason:       fmt.Sprintf("fold date dir older than %d days", cfg.KeepDays),
		})
	}

	planID := id.NewULID()
	for i := range ops {
		ops[i].PlanID = planID
	}
	nowUTC := id.FormatUTC(now)
	stats := storage.PlanStats{
		TotalUnits:  len(candidates),
		TotalOps:    len(ops),
		SafeMoveOps: len(candidates),
		ByOpType:    map[string]int{"mkdir": len(mkdirSeq), "move": len(candidates)},
	}
	return storage.PlanRecord{
		ID:          planID,
		LineageID:   id.NewULID(),
		Revision:    1,
		SnapshotID:  snap.ID,
		Kind:        "apply",
		Backend:     snap.Backend,
		LibraryRoot: libraryRoot,
		Status:      "draft",
		ContentHash: ComputePlanContentHash(snap.ID, 0, "apply", snap.Backend, libraryRoot, ops),
		Stats:       stats,
		Operations:  ops,
		CreatedAt:   nowUTC,
		UpdatedAt:   nowUTC,
	}
}
