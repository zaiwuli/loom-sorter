package planner

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// BuildInput groups all deterministic inputs to the pure Planner.
type BuildInput struct {
	LineageID      string
	Revision       int
	LibraryRoot    string
	Snapshot       storage.Snapshot
	RuleSet        *rules.RuleSet
	RuleSetVersion int
	Analysis       analyzer.AnalysisResult
	Overrides      []storage.PlanOverride
	NowUTC         string // optional fixed timestamp for deterministic tests; does not affect content_hash
}

// DecisionDetail bundles a unit's facts + final decision (post-overrides) for the Review UI.
type DecisionDetail struct {
	Facts    rules.UnitFacts `json:"facts"`
	Decision rules.Decision  `json:"decision"`
	Override string          `json:"override,omitempty"`
}

// BuildResult is returned by BuildPlan.
type BuildResult struct {
	Plan      storage.PlanRecord `json:"plan"`
	Decisions []DecisionDetail   `json:"decisions"`
}

// BuildPlan deterministically compiles Analysis + RuleSet + Overrides into an immutable Plan draft (S-ARC-02).
func BuildPlan(in BuildInput) BuildResult {
	ovMap := indexOverrides(in.Overrides)
	decisions := make([]DecisionDetail, 0, len(in.Analysis.Units))
	var conflicts []storage.PlanConflict
	stats := storage.PlanStats{
		TotalUnits: len(in.Analysis.Units),
		ByOpType:   map[string]int{},
	}

	type rawMove struct {
		unit       rules.UnitFacts
		dec        rules.Decision
		item       storage.SnapshotItem
		opType     string
		targetRel  string // relative dir under LibraryRoot
		dstName    string
		destructive bool
		reversible  bool
	}

	var moves []rawMove
	var emptyRm []storage.SnapshotItem
	var mkdirSet = map[string]bool{}
	occupiedTargets := map[string]string{} // normalized "targetRel/dstName" -> unitID

	for _, u := range in.Analysis.Units {
		dec := rules.Evaluate(in.RuleSet, u)
		appliedOv := applyOverridesToDecision(&dec, ovMap[u.StableKey])

		for _, w := range dec.Warnings {
			conflicts = append(conflicts, storage.PlanConflict{
				Code:     w,
				Blocking: false,
				UnitID:   u.UnitID,
				Message:  fmt.Sprintf("%s: %s", u.Name, w),
			})
			stats.WarningCount++
		}
		if dec.Locked {
			stats.LockedCount++
		}
		if dec.ReviewRequired {
			stats.ReviewRequired++
		}

		decisions = append(decisions, DecisionDetail{Facts: u, Decision: dec, Override: appliedOv})

		if dec.BlockingError != "" {
			conflicts = append(conflicts, storage.PlanConflict{
				Code:     "TEMPLATE_UNRESOLVED",
				Blocking: true,
				UnitID:   u.UnitID,
				Target:   dec.Target,
				Message:  fmt.Sprintf("%s: %s", u.Name, dec.BlockingError),
			})
			stats.BlockingConflicts++
			continue
		}

		item, ok := in.Analysis.ItemsByID[u.UnitID]
		if !ok {
			continue
		}
		switch dec.Action {
		case "skip":
			continue
		case "rmdir_empty":
			emptyRm = append(emptyRm, item)
			continue
		}

		targetRel := cleanRel(dec.Target)
		opType := "move_rename"
		destructive := false
		reversible := true

		switch dec.Action {
		case "rename":
			targetRel = cleanRel(path.Dir(item.RelPath))
			opType = "rename"
		case "trash":
			opType = "trash"
			destructive = true
			targetRel = path.Join(".sorter-trash", "pending", cleanRel(path.Dir(item.RelPath)))
			dec.NameAfter = item.Name
		case "quarantine":
			opType = "quarantine"
			destructive = true
			if targetRel == "" {
				targetRel = ".sorter-quarantine/待核验"
			}
			dec.NameAfter = item.Name
		case "move", "group_series":
			if targetRel == "" {
				targetRel = cleanRel(path.Dir(item.RelPath))
			}
			if targetRel == cleanRel(path.Dir(item.RelPath)) {
				if dec.NameAfter == item.Name {
					continue // noop (S-MAT-03)
				}
				opType = "rename"
			} else if dec.NameAfter == item.Name {
				opType = "move"
			}
		case "flatten_shell":
			opType = "move"
		}

		// CYCLE check: cannot move a directory into its own subtree (§6.4)
		if item.Kind == "dir" && targetRel != "" {
			srcRel := cleanRel(item.RelPath)
			dstFull := cleanRel(path.Join(targetRel, dec.NameAfter))
			if srcRel != "" && (dstFull == srcRel || strings.HasPrefix(dstFull, srcRel+"/")) {
				conflicts = append(conflicts, storage.PlanConflict{
					Code:     "CYCLE",
					Blocking: true,
					UnitID:   u.UnitID,
					Target:   dstFull,
					Message:  fmt.Sprintf("禁止将目录 %q 移入自身子树 %q", srcRel, dstFull),
				})
				stats.BlockingConflicts++
				continue
			}
		}

		// Check noop when src & dst match under same root (S-MAT-03)
		if opType != "trash" && opType != "quarantine" {
			curDir := cleanRel(path.Dir(item.RelPath))
			if curDir == targetRel && item.Name == dec.NameAfter && in.Snapshot.RootRef == in.LibraryRoot {
				continue
			}
		}

		// INTRA_PLAN_COLLISION check & S-CON-04 suffix resolution
		dstName := dec.NameAfter
		if dstName == "" {
			dstName = item.Name
		}
		normKey := strings.ToLower(path.Join(targetRel, dstName))
		if prevUnit, dup := occupiedTargets[normKey]; dup && prevUnit != u.UnitID {
			if in.RuleSet.Defaults.Conflict == "rename_suffix" {
				resolved, ok := resolveCollisionSuffix(targetRel, dstName, item.Kind == "dir", occupiedTargets)
				if !ok {
					conflicts = append(conflicts, storage.PlanConflict{
						Code:     "INTRA_PLAN_COLLISION",
						Blocking: true,
						UnitID:   u.UnitID,
						Target:   path.Join(targetRel, dstName),
						Message:  fmt.Sprintf("计划内目标路径碰撞且序号 (2..99) 耗尽: %s", dstName),
					})
					stats.BlockingConflicts++
					continue
				}
				dstName = resolved
				normKey = strings.ToLower(path.Join(targetRel, dstName))
			} else {
				conflicts = append(conflicts, storage.PlanConflict{
					Code:     "INTRA_PLAN_COLLISION",
					Blocking: true,
					UnitID:   u.UnitID,
					Target:   path.Join(targetRel, dstName),
					Message:  fmt.Sprintf("计划内多源撞目标: %s", path.Join(targetRel, dstName)),
				})
				stats.BlockingConflicts++
				continue
			}
		}
		occupiedTargets[normKey] = u.UnitID

		if targetRel != "" && targetRel != "." {
			mkdirSet[targetRel] = true
		}

		moves = append(moves, rawMove{
			unit:        u,
			dec:         dec,
			item:        item,
			opType:      opType,
			targetRel:   targetRel,
			dstName:     dstName,
			destructive: destructive,
			reversible:  reversible,
		})

		// Bind sidecar files to follow their primary video with synchronized stem rename (§6.3)
		for _, scID := range u.SidecarItemIDs {
			scItem, exists := in.Analysis.ItemsByID[scID]
			if !exists {
				continue
			}
			scDstName := computeSidecarTargetName(item.Name, dstName, scItem.Name)
			scKey := strings.ToLower(path.Join(targetRel, scDstName))
			occupiedTargets[scKey] = scID
			moves = append(moves, rawMove{
				unit:        u,
				dec:         dec,
				item:        scItem,
				opType:      opType,
				targetRel:   targetRel,
				dstName:     scDstName,
				destructive: destructive,
				reversible:  reversible,
			})
		}
	}

	// Add shell dirs for bottom-up empty cleanup if auto_clean_empty_dirs is enabled
	if in.RuleSet.Defaults.AutoCleanEmptyDirs {
		for _, sh := range in.Analysis.ShellDirs {
			if !sh.Flags.Protected && !sh.Flags.Locked {
				emptyRm = append(emptyRm, sh)
			}
		}
	}

	// Strict S-SAF-09 ordering:
	// 1. mkdir (shallowest first)
	// 2. move / rename / move_rename (deepest first)
	// 3. merge_into
	// 4. trash / quarantine
	// 5. rmdir_empty (deepest / bottom-up first)
	var ops []storage.PlanOperation
	seq := 0
	mkdirSeqByPath := map[string]int{}

	mkdirList := make([]string, 0, len(mkdirSet))
	for dir := range mkdirSet {
		mkdirList = append(mkdirList, dir)
	}
	sort.Slice(mkdirList, func(i, j int) bool {
		di := strings.Count(mkdirList[i], "/")
		dj := strings.Count(mkdirList[j], "/")
		if di != dj {
			return di < dj
		}
		return mkdirList[i] < mkdirList[j]
	})
	for _, dir := range mkdirList {
		seq++
		mkdirSeqByPath[dir] = seq
		ops = append(ops, storage.PlanOperation{
			Seq:          seq,
			OpType:       "mkdir",
			SrcRef:       storage.BackendRef{Path: in.LibraryRoot},
			DstParentRef: resolveTargetParentRef(in.Snapshot.Backend, in.LibraryRoot, dir),
			DstName:      dir,
			Precondition: storage.JournalPre{Exists: true},
			Inverse:      storage.JournalRef{Ref: dir, Parent: in.LibraryRoot, Name: path.Base(dir)},
			Reversible:   true,
			Destructive:  false,
			Reason:       "ensure target directory",
		})
	}

	var normalMoves, destMoves []rawMove
	for _, m := range moves {
		if m.opType == "trash" || m.opType == "quarantine" {
			destMoves = append(destMoves, m)
		} else {
			normalMoves = append(normalMoves, m)
		}
	}
	sortMovesDeepestFirst := func(list []rawMove) {
		sort.Slice(list, func(i, j int) bool {
			if list[i].item.Depth != list[j].item.Depth {
				return list[i].item.Depth > list[j].item.Depth
			}
			return list[i].item.RelPath < list[j].item.RelPath
		})
	}
	sortMovesDeepestFirst(normalMoves)
	sortMovesDeepestFirst(destMoves)

	appendMoveOp := func(m rawMove) {
		seq++
		var deps []int
		if mkSeq, ok := mkdirSeqByPath[m.targetRel]; ok {
			deps = append(deps, mkSeq)
		}
		ops = append(ops, storage.PlanOperation{
			Seq:          seq,
			OpType:       m.opType,
			UnitID:       m.unit.UnitID,
			SrcRef:       m.item.BackendRef,
			DstParentRef: resolveTargetParentRef(in.Snapshot.Backend, in.LibraryRoot, m.targetRel),
			DstName:      m.dstName,
			Precondition: storage.JournalPre{
				Exists: true,
				Size:   m.item.Size,
				SHA1:   m.item.SHA1,
				Mtime:  m.item.Mtime,
			},
			Inverse: storage.JournalRef{
				Ref:    refString(m.item.BackendRef),
				Parent: m.item.BackendRef.ParentCID,
				Name:   m.item.Name,
			},
			Reversible:  m.reversible,
			Destructive: m.destructive,
			DependsOn:   deps,
			RuleID:      m.dec.RuleID,
			Reason:      m.targetRel,
		})
	}
	for _, m := range normalMoves {
		appendMoveOp(m)
	}
	for _, m := range destMoves {
		appendMoveOp(m)
	}

	// Bottom-up empty dir cleanup (deduplicated)
	sort.Slice(emptyRm, func(i, j int) bool {
		if emptyRm[i].Depth != emptyRm[j].Depth {
			return emptyRm[i].Depth > emptyRm[j].Depth
		}
		return emptyRm[i].RelPath > emptyRm[j].RelPath
	})
	seenEmpty := map[string]bool{}
	for _, d := range emptyRm {
		if seenEmpty[d.ItemID] {
			continue
		}
		seenEmpty[d.ItemID] = true
		seq++
		ops = append(ops, storage.PlanOperation{
			Seq:          seq,
			OpType:       "rmdir_empty",
			UnitID:       d.ItemID,
			SrcRef:       d.BackendRef,
			DstName:      d.Name,
			Precondition: storage.JournalPre{Exists: true},
			Inverse:      storage.JournalRef{Ref: refString(d.BackendRef), Parent: d.BackendRef.ParentCID, Name: d.Name},
			Reversible:   true,
			Destructive:  true,
			RuleID:       "builtin:empty-dir",
			Reason:       "remove empty directory bottom-up",
		})
	}

	// Assign waves: Wave 1 = Canary <= 50 ops; subsequent waves <= 1500 (p115/cd2) or <= 5000 (local) (S-SAF-10, S-SAF-11)
	waveCap := 5000
	if in.Snapshot.Backend == "p115" || in.Snapshot.Backend == "cd2" {
		waveCap = 1500
	}
	for i := range ops {
		if i < 50 {
			ops[i].Wave = 1
		} else {
			ops[i].Wave = 2 + (i-50)/waveCap
		}
		stats.ByOpType[ops[i].OpType]++
		if ops[i].Destructive {
			stats.DestructiveCount++
		}
		if !ops[i].Reversible {
			stats.IrreversibleCount++
		}
		switch ops[i].OpType {
		case "move", "rename", "move_rename":
			stats.SafeMoveOps++
		case "trash":
			stats.TrashCount++
		case "quarantine":
			stats.QuarantineCount++
		case "merge_into":
			stats.MergeCount++
		case "rmdir_empty":
			stats.RmdirEmptyCount++
		}
	}
	stats.TotalOps = len(ops)

	// Deterministic content hash (S-ARC-02, S-DM-03)
	contentHash := ComputePlanContentHash(in.Snapshot.ID, in.RuleSetVersion, "apply", in.Snapshot.Backend, in.LibraryRoot, ops)

	now := in.NowUTC
	if now == "" {
		now = id.NowUTC()
	}
	lineage := in.LineageID
	if lineage == "" {
		lineage = id.NewULID()
	}
	rev := in.Revision
	if rev <= 0 {
		rev = 1
	}
	planID := id.NewULID()
	for i := range ops {
		ops[i].PlanID = planID
	}

	decJS, _ := json.Marshal(decisions)
	plan := storage.PlanRecord{
		ID:             planID,
		LineageID:      lineage,
		Revision:       rev,
		SnapshotID:     in.Snapshot.ID,
		RuleSetVersion: in.RuleSetVersion,
		Kind:           "apply",
		Backend:        in.Snapshot.Backend,
		LibraryRoot:    in.LibraryRoot,
		Status:         "draft",
		ContentHash:    contentHash,
		Stats:          stats,
		Conflicts:      conflicts,
		DecisionsJSON:  string(decJS),
		Operations:     ops,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	return BuildResult{Plan: plan, Decisions: decisions}
}

// ComputePlanContentHash produces a canonical SHA-256 hash independent of PlanID or timestamps (S-ARC-02).
func ComputePlanContentHash(snapshotID string, ruleVer int, kind, backend, libraryRoot string, ops []storage.PlanOperation) string {
	type canonicalOp struct {
		Seq          int                `json:"seq"`
		OpType       string             `json:"op_type"`
		UnitID       string             `json:"unit_id"`
		SrcRef       storage.BackendRef `json:"src_ref"`
		DstParentRef storage.BackendRef `json:"dst_parent_ref"`
		DstName      string             `json:"dst_name"`
		Destructive  bool               `json:"destructive"`
		Reversible   bool               `json:"reversible"`
	}
	cOps := make([]canonicalOp, len(ops))
	for i, op := range ops {
		cOps[i] = canonicalOp{
			Seq: op.Seq, OpType: op.OpType, UnitID: op.UnitID,
			SrcRef: op.SrcRef, DstParentRef: op.DstParentRef, DstName: op.DstName,
			Destructive: op.Destructive, Reversible: op.Reversible,
		}
	}
	payload, _ := json.Marshal(struct {
		SnapshotID  string        `json:"snapshot_id"`
		RuleVer     int           `json:"rule_ver"`
		Kind        string        `json:"kind"`
		Backend     string        `json:"backend"`
		LibraryRoot string        `json:"library_root"`
		Ops         []canonicalOp `json:"ops"`
	}{
		SnapshotID: snapshotID, RuleVer: ruleVer, Kind: kind,
		Backend: backend, LibraryRoot: libraryRoot, Ops: cOps,
	})
	return id.SHA256Hex(payload)
}

// CanAutoExecute strictly verifies all 5 clauses of S-SAF-06.
func CanAutoExecute(plan storage.PlanRecord, decisions []DecisionDetail, rs *rules.RuleSet) (bool, string) {
	if plan.Stats.BlockingConflicts > 0 {
		return false, "blocking conflicts present"
	}
	if plan.Stats.ReviewRequired > 0 || plan.Stats.LockedCount > 0 {
		return false, "review_required or locked items present"
	}
	maxAuto := 50
	if rs != nil && rs.Defaults.MaxAutoItems > 0 {
		maxAuto = rs.Defaults.MaxAutoItems
		if maxAuto > 500 {
			maxAuto = 500
		}
	}
	if len(plan.Operations) == 0 {
		return false, "no operations"
	}
	if len(plan.Operations) > maxAuto {
		return false, fmt.Sprintf("ops (%d) exceed max_auto_items (%d)", len(plan.Operations), maxAuto)
	}
	for _, op := range plan.Operations {
		switch op.OpType {
		case "mkdir", "move", "rename", "move_rename":
		default:
			return false, fmt.Sprintf("disallowed op_type for auto_safe_only: %s", op.OpType)
		}
	}
	for _, d := range decisions {
		if d.Decision.Action != "skip" && !d.Decision.AutoSafe {
			return false, fmt.Sprintf("rule %s is not marked auto_safe", d.Decision.RuleID)
		}
	}
	return true, ""
}

func indexOverrides(list []storage.PlanOverride) map[string]map[string]string {
	m := map[string]map[string]string{}
	for _, ov := range list {
		if m[ov.StableKey] == nil {
			m[ov.StableKey] = map[string]string{}
		}
		m[ov.StableKey][ov.Field] = ov.Value
	}
	return m
}

func applyOverridesToDecision(dec *rules.Decision, fields map[string]string) string {
	if len(fields) == 0 {
		return ""
	}
	var applied []string
	if v, ok := fields["exclude"]; ok && (v == "true" || v == "1") {
		dec.Action = "skip"
		dec.ReviewRequired = false
		dec.BlockingError = ""
		applied = append(applied, "exclude")
	}
	if v, ok := fields["pin"]; ok && (v == "true" || v == "1") {
		dec.Action = "skip"
		dec.ReviewRequired = false
		applied = append(applied, "pin")
	}
	if v, ok := fields["target"]; ok && v != "" {
		if err := rules.ValidateRelativeTarget(v); err == nil {
			dec.Target = v
			if dec.Action == "skip" {
				dec.Action = "move"
			}
			dec.BlockingError = ""
			dec.ReviewRequired = false
			applied = append(applied, "target")
		}
	}
	if v, ok := fields["category"]; ok && v != "" {
		if err := rules.ValidateRelativeTarget(v); err == nil {
			dec.Target = v
			dec.Action = "move"
			dec.BlockingError = ""
			dec.ReviewRequired = false
			applied = append(applied, "category")
		}
	}
	if v, ok := fields["name"]; ok && v != "" {
		dec.NameAfter = v
		applied = append(applied, "name")
	}
	return strings.Join(applied, ",")
}

func resolveCollisionSuffix(targetRel, dstName string, isDir bool, occupied map[string]string) (string, bool) {
	stem, ext := rules.SafeFileExt(dstName, isDir)
	for n := 2; n <= 99; n++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, n, ext)
		key := strings.ToLower(path.Join(targetRel, cand))
		if _, exists := occupied[key]; !exists {
			return cand, true
		}
	}
	return "", false
}

func computeSidecarTargetName(origPrimary, newPrimary, origSidecar string) string {
	origPStem, _ := rules.SafeFileExt(origPrimary, false)
	newPStem, _ := rules.SafeFileExt(newPrimary, false)
	scStem, scExt := rules.SafeFileExt(origSidecar, false)
	if len(scStem) >= len(origPStem) && strings.EqualFold(scStem[:len(origPStem)], origPStem) {
		suffix := scStem[len(origPStem):]
		return newPStem + suffix + scExt
	}
	return newPStem + scExt
}

func resolveTargetParentRef(backend, libraryRoot, relDir string) storage.BackendRef {
	if backend == "local" {
		if relDir == "" || relDir == "." {
			return storage.BackendRef{Path: libraryRoot}
		}
		return storage.BackendRef{Path: filepath.Join(libraryRoot, filepath.FromSlash(relDir))}
	}
	if backend == "cd2" {
		root := strings.ReplaceAll(strings.TrimSpace(libraryRoot), "\\", "/")
		if root == "" {
			root = "/"
		}
		if !strings.HasPrefix(root, "/") {
			root = "/" + root
		}
		if relDir == "" || relDir == "." {
			return storage.BackendRef{Path: path.Clean(root)}
		}
		return storage.BackendRef{Path: path.Clean(path.Join(root, relDir))}
	}
	// p115: Path carries relative target path under LibraryRoot (resolved during mkdir wave)
	return storage.BackendRef{Path: relDir, ParentCID: libraryRoot}
}

func cleanRel(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	p = path.Clean(p)
	if p == "." || p == "/" {
		return ""
	}
	return strings.TrimPrefix(p, "/")
}

func refString(r storage.BackendRef) string {
	if r.FID != "" {
		return "fid:" + r.FID
	}
	return r.Path
}
