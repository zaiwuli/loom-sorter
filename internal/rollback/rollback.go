package rollback

import (
	"context"
	"fmt"
	"path"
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

	// Collect all applied entries. Failed-but-uncertain entries (write may
	// have landed remotely before the error) are included as reversal
	// candidates too: the rollback execution re-verifies preconditions, so
	// reversing a never-applied op safely skips instead of stranding it.
	appliedBySeq := map[int]storage.JournalEntry{}
	var appliedSeqs []int
	for _, ent := range latest {
		isUncertainFailed := ent.Phase == "failed" && ent.Err != nil && ent.Err.Uncertain
		if ent.Phase == "applied" || isUncertainFailed {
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
					if oEnt.Op != "mkdir" && oEnt.Actual != nil && ent.Actual.Ref != "" &&
						(oEnt.Actual.Parent == ent.Actual.Ref || strings.HasPrefix(oEnt.Actual.Parent, ent.Actual.Ref+"/") || strings.HasPrefix(oEnt.Actual.Parent, ent.Actual.Ref+"\\")) {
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

		// Uncertain-failed writes have no journaled Actual (the executor only
		// records Actual on success). Probe the destination live: only if the
		// object is verifiably there do we synthesize Actual and build the
		// inverse op; otherwise surface an explicit unresolved warning
		// instead of silently skipping (which previously made the whole
		// uncertain-rollback path a no-op).
		if ent.Actual == nil && ent.Phase == "failed" && ent.Err != nil && ent.Err.Uncertain && be != nil {
			if probed, ok := probeUncertainActual(ctx, be, run.Backend, ent); ok {
				entCopy := probed
				ent.Actual = &entCopy
			} else {
				conflicts = append(conflicts, storage.PlanConflict{
					Code:     "UNCERTAIN_UNRESOLVED",
					Blocking: false,
					Seq:      seq,
					Target:   ent.Dst.Ref,
					Message:  fmt.Sprintf("seq=%d (%s) 执行结果不确定且目标探测未确认落盘，跳过自动回滚，请人工核对", seq, ent.Op),
				})
				stats.WarningCount++
				continue
			}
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

func isValidCID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// joinRemotePath joins with forward slashes for cd2 (a remote POSIX fs);
// local paths use the OS separator.
func joinRemotePath(backend, parent, name string) string {
	if backend == "cd2" {
		return path.Join(parent, name)
	}
	return filepath.Join(parent, name)
}

// probeUncertainActual live-probes the destination of an uncertain-failed
// journal entry. It returns the synthesized Actual only when the object is
// confirmed present at the destination. For partially-applied two-step
// move+rename (MOVE_RENAME_PARTIAL), the object sits at the destination
// parent under its OLD name — that still counts as applied (the inverse
// op moves it back), except for in-place renames where "found with the old
// name" proves the rename never happened.
func probeUncertainActual(ctx context.Context, be adapter.Backend, backend string, ent storage.JournalEntry) (storage.JournalRef, bool) {
	switch ent.Op {
	case "move", "rename", "move_rename", "merge_into", "trash", "quarantine":
		if backend == "p115" {
			fid := strings.TrimPrefix(ent.Src.Ref, "fid:")
			parentCID := strings.TrimPrefix(strings.TrimPrefix(ent.Dst.Parent, "fid:"), "cid:")
			if fid == "" || !isValidCID(parentCID) {
				return storage.JournalRef{}, false
			}
			st, ok, err := be.Stat(ctx, storage.BackendRef{FID: fid, ParentCID: parentCID})
			if err != nil || !ok {
				return storage.JournalRef{}, false
			}
			srcParentCID := strings.TrimPrefix(strings.TrimPrefix(ent.Src.Parent, "fid:"), "cid:")
			inPlaceRename := parentCID == srcParentCID && ent.Dst.Name != "" && ent.Dst.Name != ent.Src.Name
			if inPlaceRename && st.Name != ent.Dst.Name {
				// Still carries the old name: the rename never took effect.
				return storage.JournalRef{}, false
			}
			return storage.JournalRef{Ref: "fid:" + fid, Parent: "fid:" + parentCID, Name: st.Name}, true
		}
		// local / cd2: probe destination parent for new name first, then old
		// name (partial move). In-place renames require new-name present.
		dstPath := joinRemotePath(backend, ent.Dst.Parent, ent.Dst.Name)
		stDst, okDst, errDst := be.Stat(ctx, storage.BackendRef{Path: dstPath, ParentCID: ent.Dst.Parent})
		srcPath := joinRemotePath(backend, ent.Dst.Parent, ent.Src.Name)
		stSrc, okSrc, errSrc := be.Stat(ctx, storage.BackendRef{Path: srcPath, ParentCID: ent.Dst.Parent})
		inPlace := ent.Dst.Parent == ent.Src.Parent && ent.Dst.Name != ent.Src.Name
		if okDst && errDst == nil && stDst.Name == ent.Dst.Name {
			if inPlace && okSrc && errSrc == nil && ent.Src.Name != ent.Dst.Name {
				// Both names present in-place: ambiguous (could be a
				// pre-existing sibling file) — stay conservative.
				return storage.JournalRef{}, false
			}
			return storage.JournalRef{Ref: dstPath, Parent: ent.Dst.Parent, Name: stDst.Name}, true
		}
		if !inPlace && okSrc && errSrc == nil {
			// Moved but not renamed (MOVE_RENAME_PARTIAL landed under old name).
			return storage.JournalRef{Ref: srcPath, Parent: ent.Dst.Parent, Name: stSrc.Name}, true
		}
		return storage.JournalRef{}, false
	case "mkdir":
		if backend == "p115" {
			parentCID := strings.TrimPrefix(strings.TrimPrefix(ent.Dst.Parent, "fid:"), "cid:")
			if !isValidCID(parentCID) {
				return storage.JournalRef{}, false
			}
			entries, err := be.ListDir(ctx, storage.BackendRef{FID: parentCID})
			if err != nil {
				return storage.JournalRef{}, false
			}
			for _, e := range entries {
				if e.Kind == "dir" && e.Name == ent.Dst.Name {
					return storage.JournalRef{Ref: "fid:" + e.BackendRef.FID, Parent: "fid:" + parentCID, Name: e.Name}, true
				}
			}
			return storage.JournalRef{}, false
		}
		probePath := joinRemotePath(backend, ent.Dst.Parent, ent.Dst.Name)
		st, ok, err := be.Stat(ctx, storage.BackendRef{Path: probePath, ParentCID: ent.Dst.Parent})
		if err != nil || !ok || st.Kind != "dir" {
			return storage.JournalRef{}, false
		}
		return storage.JournalRef{Ref: probePath, Parent: ent.Dst.Parent, Name: st.Name}, true
	}
	return storage.JournalRef{}, false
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
