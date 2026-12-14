package api

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const targetPreflightTimeout = 5 * time.Second

type targetParentProbe struct {
	entries     []adapter.Entry
	missing     bool
	blocked     *adapter.Entry
	blockedPath string
}

// preflightPlanTargets checks planned move destinations against current target
// directories. The executor still rechecks at mutation time because the
// filesystem can change after preview.
func (s *Server) preflightPlanTargets(ctx context.Context, built planner.BuildResult) planner.BuildResult {
	built.Plan = s.preflightPlanRecord(ctx, built.Plan)
	return built
}

func (s *Server) preflightPlanRecord(ctx context.Context, plan storage.PlanRecord) storage.PlanRecord {
	if len(plan.Operations) == 0 {
		return plan
	}
	be, err := s.backendFor(plan.Backend)
	if err != nil || be == nil {
		return appendTargetCheckWarning(plan)
	}
	ctx, cancel := context.WithTimeout(ctx, targetPreflightTimeout)
	defer cancel()
	return addExistingTargetConflicts(ctx, plan, be)
}

func addExistingTargetConflicts(ctx context.Context, plan storage.PlanRecord, be adapter.Backend) storage.PlanRecord {
	sourceSeq := make(map[string]int)
	for _, op := range plan.Operations {
		if !isMoveOperation(op.OpType) {
			continue
		}
		key := backendRefKey(plan.Backend, op.SrcRef)
		if key == "" {
			continue
		}
		if seq, ok := sourceSeq[key]; !ok || op.Seq < seq {
			sourceSeq[key] = op.Seq
		}
	}

	parentCache := make(map[string]targetParentProbe)
	dirCache := make(map[string][]adapter.Entry)
	var unavailable bool
	for _, op := range plan.Operations {
		if !isMoveOperation(op.OpType) || op.OpType == "trash" || op.DstName == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			if !unavailable {
				plan = appendTargetCheckWarning(plan)
				unavailable = true
			}
			break
		}
		parent, err := inspectTargetParent(ctx, be, plan.Backend, op.DstParentRef, parentCache, dirCache)
		if err != nil {
			if !unavailable {
				plan = appendTargetCheckWarning(plan)
				unavailable = true
			}
			break
		}
		if parent.missing {
			continue
		}
		if parent.blocked != nil {
			target := parent.blockedPath
			plan = appendBlockingTargetConflict(plan, op, "TARGET_PARENT_IS_FILE", target, fmt.Sprintf("目标目录路径被现有文件占用：%s", target))
			continue
		}
		for _, entry := range parent.entries {
			if !targetNamesEqual(plan.Backend, entry.Name, op.DstName) {
				continue
			}
			occupantKey := backendRefKey(plan.Backend, entry.BackendRef)
			if occupantKey != "" {
				if seq, planned := sourceSeq[occupantKey]; planned && seq < op.Seq {
					break // This item is moved away by an earlier operation.
				}
			}
			code := "TARGET_EXISTS_FILE"
			if entry.Kind == "dir" {
				code = "TARGET_EXISTS_DIR"
			}
			target := joinTargetPath(plan.Backend, op.DstParentRef, op.DstName)
			plan = appendBlockingTargetConflict(plan, op, code, target, fmt.Sprintf("目标路径已存在，请调整目标或先移走现有项目：%s", target))
			break
		}
	}
	return plan
}

func inspectTargetParent(ctx context.Context, be adapter.Backend, backend string, ref storage.BackendRef, parentCache map[string]targetParentProbe, dirCache map[string][]adapter.Entry) (targetParentProbe, error) {
	if backend != "p115" {
		key := backendRefKey(backend, ref)
		if cached, ok := parentCache[key]; ok {
			return cached, nil
		}
		entry, exists, err := be.Stat(ctx, ref)
		if err != nil {
			return targetParentProbe{}, err
		}
		if !exists {
			probe := targetParentProbe{missing: true}
			parentCache[key] = probe
			return probe, nil
		}
		if entry.Kind != "dir" {
			entryCopy := entry
			probe := targetParentProbe{blocked: &entryCopy, blockedPath: ref.Path}
			parentCache[key] = probe
			return probe, nil
		}
		entries, err := be.ListDir(ctx, ref)
		if err != nil {
			return targetParentProbe{}, err
		}
		probe := targetParentProbe{entries: entries}
		parentCache[key] = probe
		return probe, nil
	}

	rootCID := strings.TrimSpace(ref.ParentCID)
	if rootCID == "" {
		return targetParentProbe{}, fmt.Errorf("p115 target parent CID is missing")
	}
	parentRel := strings.Trim(strings.ReplaceAll(ref.Path, "\\", "/"), "/")
	cacheKey := "p115-parent:" + rootCID + "/" + parentRel
	if cached, ok := parentCache[cacheKey]; ok {
		return cached, nil
	}
	curCID := rootCID
	var walked []string
	if parentRel != "" && parentRel != "." {
		for _, segment := range strings.Split(parentRel, "/") {
			entries, err := listP115Dir(ctx, be, curCID, dirCache)
			if err != nil {
				return targetParentProbe{}, err
			}
			found := false
			for _, entry := range entries {
				if entry.Name != segment {
					continue
				}
				if entry.Kind != "dir" {
					entryCopy := entry
					blockedParts := append(append([]string(nil), walked...), segment)
					probe := targetParentProbe{blocked: &entryCopy, blockedPath: path.Join(blockedParts...)}
					parentCache[cacheKey] = probe
					return probe, nil
				}
				curCID = entry.BackendRef.FID
				walked = append(walked, segment)
				found = true
				break
			}
			if !found {
				probe := targetParentProbe{missing: true}
				parentCache[cacheKey] = probe
				return probe, nil
			}
		}
	}
	entries, err := listP115Dir(ctx, be, curCID, dirCache)
	if err != nil {
		return targetParentProbe{}, err
	}
	probe := targetParentProbe{entries: entries}
	parentCache[cacheKey] = probe
	return probe, nil
}

func listP115Dir(ctx context.Context, be adapter.Backend, cid string, cache map[string][]adapter.Entry) ([]adapter.Entry, error) {
	if entries, ok := cache[cid]; ok {
		return entries, nil
	}
	entries, err := be.ListDir(ctx, storage.BackendRef{FID: cid})
	if err != nil {
		return nil, err
	}
	cache[cid] = entries
	return entries, nil
}

func appendBlockingTargetConflict(plan storage.PlanRecord, op storage.PlanOperation, code, target, message string) storage.PlanRecord {
	plan.Conflicts = append(plan.Conflicts, storage.PlanConflict{Code: code, Blocking: true, UnitID: op.UnitID, Seq: op.Seq, Target: target, Message: message})
	plan.Stats.BlockingConflicts++
	return plan
}

func appendTargetCheckWarning(plan storage.PlanRecord) storage.PlanRecord {
	plan.Conflicts = append(plan.Conflicts, storage.PlanConflict{Code: "TARGET_CHECK_UNAVAILABLE", Message: "无法完整检查部分目标目录，执行时仍会校验目标是否已存在"})
	plan.Stats.WarningCount++
	return plan
}

func isMoveOperation(opType string) bool {
	switch opType {
	case "move", "rename", "move_rename", "quarantine", "trash":
		return true
	default:
		return false
	}
}

func backendRefKey(backend string, ref storage.BackendRef) string {
	if backend == "p115" {
		if ref.FID == "" {
			return ""
		}
		return "fid:" + strings.TrimSpace(ref.FID)
	}
	if strings.TrimSpace(ref.Path) == "" {
		return ""
	}
	if backend == "cd2" {
		return "path:" + path.Clean(strings.ReplaceAll(ref.Path, "\\", "/"))
	}
	clean := filepath.Clean(ref.Path)
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	return "path:" + clean
}

func targetNamesEqual(backend, a, b string) bool {
	if backend == "local" && runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func joinTargetPath(backend string, parent storage.BackendRef, name string) string {
	if backend == "p115" {
		return strings.Trim(strings.Trim(strings.ReplaceAll(parent.Path, "\\", "/"), "/")+"/"+name, "/")
	}
	if backend == "cd2" {
		return path.Join(parent.Path, name)
	}
	return filepath.Join(parent.Path, name)
}
