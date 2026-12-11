package rollback

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// BuildRollbackPlan constructs a kind="rollback" Plan draft from a Run's append-only Journal (S-RB-01..07).
// selectedSeqs may be empty to roll back the entire run, or non-empty for selective rollback with dependency closure.
func BuildRollbackPlan(ctx context.Context, store *storage.Store, be adapter.Backend, runID string, selectedSeqs []int) (storage.PlanRecord, error) {
	run, ok, err := store.GetRun(runID)
	if err != nil {
		return storage.PlanRecord{}, err
	}
	if !ok {
		return storage.PlanRecord{}, fmt.Errorf("RUN_NOT_FOUND: %s", runID)
	}
	entries, err := store.ReadJournal(runID)
	if err != nil {
		return storage.PlanRecord{}, err
	}
	latest := storage.LatestJournalBySeq(entries)

	// Collect all applied entries
	appliedBySeq := map[int]storage.JournalEntry{}
	var appliedSeqs []int
	for _, ent := range latest {
		if ent.Phase == "applied" {
			appliedBySeq[ent.Seq] = ent
			appliedSeqs = append(appliedSeqs, ent.Seq)
		}
	}

	// Filter & dependency closure (S-RB-03): if rolling back a mkdir, ensure no un-rolled-back moved items depend on it;
	// if rolling back a move into a newly created dir, do NOT force removing the dir unless selected.
	selected := map[int]bool{}
	if len(selectedSeqs) == 0 {
		for _, seq := range appliedSeqs {
			selected[seq] = true
		}
	} else {
		for _, seq := range selectedSeqs {
			if _, exists := appliedBySeq[seq]; exists {
				selected[seq] = true
			}
		}
		// Dependency closure: if a mkdir is selected, include all applied moves that landed inside that dir.
		for seq := range selected {
			ent := appliedBySeq[seq]
			if ent.Op == "mkdir" && ent.Actual != nil {
				for oSeq, oEnt := range appliedBySeq {
					if oEnt.Op != "mkdir" && oEnt.Actual != nil && strings.Contains(oEnt.Actual.Parent, ent.Actual.Name) {
						selected[oSeq] = true
					}
				}
			}
		}
	}

	// Process in reverse seq order (S-RB-01)
	var targetSeqs []int
	for seq := range selected {
		targetSeqs = append(targetSeqs, seq)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(targetSeqs)))

	var ops []storage.PlanOperation
	var conflicts []storage.PlanConflict
	stats := storage.PlanStats{ByOpType: map[string]int{}}
	outSeq := 0

	for _, seq := range targetSeqs {
		ent := appliedBySeq[seq]
		stats.TotalUnits++
		if !ent.Reversible || ent.Op == "purge" {
			conflicts = append(conflicts, storage.PlanConflict{
				Code:     "IRREVERSIBLE",
				Blocking: false,
				Seq:      seq,
				Message:  fmt.Sprintf("seq=%d (%s) 为不可逆操作，无法回滚", seq, ent.Op),
			})
			stats.IrreversibleCount++
			stats.WarningCount++
			continue
		}

		// S-RB-02: Verify live state still matches journal actual (DRIFTED check)
		if be != nil && ent.Actual != nil && ent.Op != "rmdir_empty" {
			curRef := journalRefToBackendRef(run.Backend, *ent.Actual)
			st, exists, statErr := be.Stat(ctx, curRef)
			if statErr != nil || !exists || (ent.Actual.Name != "" && st.Name != "" && ent.Op != "mkdir" && st.Name != ent.Actual.Name) {
				conflicts = append(conflicts, storage.PlanConflict{
					Code:     "DRIFTED",
					Blocking: false,
					Seq:      seq,
					Target:   ent.Actual.Ref,
					Message:  fmt.Sprintf("seq=%d 当前状态已偏离执行日志 actual (%s)，跳过回滚", seq, ent.Actual.Ref),
				})
				stats.WarningCount++
				continue
			}
		}

		switch ent.Op {
		case "move", "rename", "move_rename", "merge_into", "trash", "quarantine":
			if ent.Actual == nil {
				continue
			}
			outSeq++
			srcRef := journalRefToBackendRef(run.Backend, *ent.Actual)
			dstParent := parentRefFromJournal(run.Backend, ent.Src.Parent)
			ops = append(ops, storage.PlanOperation{
				Seq:          outSeq,
				OpType:       "move_rename",
				SrcRef:       srcRef,
				DstParentRef: dstParent,
				DstName:      ent.Src.Name,
				Precondition: storage.JournalPre{Exists: true, Size: ent.Pre.Size, SHA1: ent.Pre.SHA1},
				Inverse:      *ent.Actual,
				Reversible:   true,
				Destructive:  false,
				Wave:         1 + (outSeq-1)/50,
				RuleID:       "rollback",
				Reason:       fmt.Sprintf("rollback seq=%d (%s)", seq, ent.Op),
			})
			stats.SafeMoveOps++
			stats.ByOpType["move_rename"]++

		case "mkdir":
			if ent.Actual == nil {
				continue
			}
			outSeq++
			ops = append(ops, storage.PlanOperation{
				Seq:          outSeq,
				OpType:       "rmdir_empty",
				SrcRef:       journalRefToBackendRef(run.Backend, *ent.Actual),
				DstName:      ent.Actual.Name,
				Precondition: storage.JournalPre{Exists: true},
				Inverse:      *ent.Actual,
				Reversible:   true,
				Destructive:  true,
				Wave:         1 + (outSeq-1)/50,
				RuleID:       "rollback",
				Reason:       fmt.Sprintf("rollback mkdir seq=%d", seq),
			})
			stats.RmdirEmptyCount++
			stats.DestructiveCount++
			stats.ByOpType["rmdir_empty"]++

		case "rmdir_empty":
			// S-RB-07: inverse of rmdir_empty is mkdir
			outSeq++
			ops = append(ops, storage.PlanOperation{
				Seq:          outSeq,
				OpType:       "mkdir",
				SrcRef:       storage.BackendRef{Path: run.LibraryRoot},
				DstParentRef: parentRefFromJournal(run.Backend, ent.Src.Parent),
				DstName:      ent.Src.Name,
				Precondition: storage.JournalPre{Exists: true},
				Inverse:      ent.Src,
				Reversible:   true,
				Destructive:  false,
				Wave:         1,
				RuleID:       "rollback",
				Reason:       fmt.Sprintf("rollback rmdir_empty seq=%d", seq),
			})
			stats.ByOpType["mkdir"]++
		}
	}

	stats.TotalOps = len(ops)
	planID := id.NewULID()
	for i := range ops {
		ops[i].PlanID = planID
	}
	now := id.NowUTC()
	plan := storage.PlanRecord{
		ID:          planID,
		LineageID:   id.NewULID(),
		Revision:    1,
		Kind:        "rollback",
		Backend:     run.Backend,
		LibraryRoot: run.LibraryRoot,
		Status:      "draft",
		ContentHash: planner.ComputePlanContentHash(runID, 0, "rollback", run.Backend, run.LibraryRoot, ops),
		Stats:       stats,
		Conflicts:   conflicts,
		Operations:  ops,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return plan, nil
}

// BuildPurgePlan constructs an explicit irreversible kind="purge" Plan for permanently deleting a .sorter-trash run dir (S-SAF-07).
func BuildPurgePlan(backend, libraryRoot, trashRunID string) (storage.PlanRecord, error) {
	if strings.TrimSpace(trashRunID) == "" || strings.ContainsAny(trashRunID, `/\..`) {
		return storage.PlanRecord{}, fmt.Errorf("INVALID_TRASH_RUN_ID")
	}
	var srcRef storage.BackendRef
	if backend == "local" {
		srcRef = storage.BackendRef{Path: filepath.Join(libraryRoot, ".sorter-trash", trashRunID)}
	} else if backend == "cd2" {
		root := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(libraryRoot), "\\", "/"), "/")
		if root == "" {
			root = "/"
		}
		srcRef = storage.BackendRef{Path: root + "/.sorter-trash/" + trashRunID}
	} else if backend == "p115" {
		return storage.PlanRecord{}, fmt.Errorf("NOT_SUPPORTED: p115 回收站永久清理暂未开放，防止误删非回收站文件")
	} else {
		return storage.PlanRecord{}, fmt.Errorf("UNSUPPORTED_BACKEND: %s", backend)
	}
	planID := id.NewULID()
	ops := []storage.PlanOperation{{
		PlanID:       planID,
		Seq:          1,
		OpType:       "purge",
		SrcRef:       srcRef,
		DstName:      trashRunID,
		Precondition: storage.JournalPre{Exists: true},
		Reversible:   false,
		Destructive:  true,
		Wave:         1,
		RuleID:       "purge:trash",
		Reason:       "permanently delete .sorter-trash/" + trashRunID + " (irreversible)",
	}}
	now := id.NowUTC()
	return storage.PlanRecord{
		ID:          planID,
		LineageID:   id.NewULID(),
		Revision:    1,
		Kind:        "purge",
		Backend:     backend,
		LibraryRoot: libraryRoot,
		Status:      "draft",
		ContentHash: planner.ComputePlanContentHash(trashRunID, 0, "purge", backend, libraryRoot, ops),
		Stats: storage.PlanStats{
			TotalUnits:        1,
			TotalOps:          1,
			DestructiveCount:  1,
			IrreversibleCount: 1,
			ByOpType:          map[string]int{"purge": 1},
		},
		Operations: ops,
		CreatedAt:  now,
		UpdatedAt:  now,
	}, nil
}

func journalRefToBackendRef(backend string, jr storage.JournalRef) storage.BackendRef {
	if backend == "p115" {
		return storage.BackendRef{
			FID:       strings.TrimPrefix(jr.Ref, "fid:"),
			ParentCID: strings.TrimPrefix(jr.Parent, "fid:"),
		}
	}
	return storage.BackendRef{Path: jr.Ref, ParentCID: jr.Parent}
}

func parentRefFromJournal(backend, parent string) storage.BackendRef {
	if backend == "p115" {
		return storage.BackendRef{FID: strings.TrimPrefix(parent, "fid:")}
	}
	return storage.BackendRef{Path: parent}
}
