package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/planner"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const slowTargetPreflightThreshold = 500 * time.Millisecond

type targetParentProbe struct {
	entries     []adapter.Entry
	entryIndex  map[string]adapter.Entry
	missing     bool
	blocked     *adapter.Entry
	blockedPath string
	err         error
	errReason   string
}

func indexTargetEntries(backend string, entries []adapter.Entry) map[string]adapter.Entry {
	if len(entries) == 0 {
		return nil
	}
	idx := make(map[string]adapter.Entry, len(entries))
	for _, e := range entries {
		k := targetNameKey(backend, e.Name)
		if _, exists := idx[k]; !exists {
			idx[k] = e
		}
	}
	return idx
}

// TargetPreflightMetrics captures latency, coverage, and skip reasons for a
// single plan preflight pass.
type TargetPreflightMetrics struct {
	Backend     string         `json:"backend"`
	Elapsed     time.Duration  `json:"-"`
	ElapsedMs   int64          `json:"elapsed_ms"`
	CheckedOps  int            `json:"checked_ops"`
	SkippedOps  int            `json:"skipped_ops"`
	Conflicts   int            `json:"conflicts"`
	SkipReasons map[string]int `json:"skip_reasons,omitempty"`
}

func (m *TargetPreflightMetrics) addSkip(reason string, n int) {
	if n <= 0 {
		return
	}
	m.SkippedOps += n
	if m.SkipReasons == nil {
		m.SkipReasons = make(map[string]int)
	}
	m.SkipReasons[reason] += n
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
	started := time.Now()
	be, err := s.backendFor(plan.Backend)
	if err != nil || be == nil {
		eligible := countPreflightEligibleOps(plan.Operations)
		metrics := TargetPreflightMetrics{
			Backend:   plan.Backend,
			Elapsed:   time.Since(started),
			ElapsedMs: time.Since(started).Milliseconds(),
		}
		metrics.addSkip("backend_unavailable", eligible)
		plan = appendTargetCheckWarning(plan)
		s.recordPreflightMetrics(metrics)
		return plan
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.EffectivePreflightTimeout())
	defer cancel()
	plan, metrics := addExistingTargetConflictsWithMetrics(ctx, plan, be)
	s.recordPreflightMetrics(metrics)
	return plan
}

func (s *Server) recordPreflightMetrics(metrics TargetPreflightMetrics) {
	if s.bus != nil {
		s.bus.Publish("plan.preflight", metrics)
	}
	if s.store != nil && (metrics.SkippedOps > 0 || metrics.Elapsed >= slowTargetPreflightThreshold) {
		level := "info"
		if metrics.SkippedOps > 0 {
			level = "warn"
		}
		reasonSummary := formatSkipReasons(metrics.SkipReasons)
		msg := fmt.Sprintf("目标预检完成（backend=%s，耗时=%dms，已检=%d，跳过=%d，冲突=%d）",
			metrics.Backend, metrics.ElapsedMs, metrics.CheckedOps, metrics.SkippedOps, metrics.Conflicts)
		if reasonSummary != "" {
			msg += "，跳过原因：" + reasonSummary
		}
		s.logEvent(level, "preflight", msg)
	}
}

func formatSkipReasons(reasons map[string]int) string {
	if len(reasons) == 0 {
		return ""
	}
	keys := make([]string, 0, len(reasons))
	for k := range reasons {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, reasons[k]))
	}
	return strings.Join(parts, ", ")
}

func countPreflightEligibleOps(ops []storage.PlanOperation) int {
	n := 0
	for _, op := range ops {
		if isPreflightEligibleOp(op) {
			n++
		}
	}
	return n
}

func isPreflightEligibleOp(op storage.PlanOperation) bool {
	return isMoveOperation(op.OpType) && op.OpType != "trash" && op.DstName != ""
}

func addExistingTargetConflicts(ctx context.Context, plan storage.PlanRecord, be adapter.Backend) storage.PlanRecord {
	plan, _ = addExistingTargetConflictsWithMetrics(ctx, plan, be)
	return plan
}

func addExistingTargetConflictsWithMetrics(ctx context.Context, plan storage.PlanRecord, be adapter.Backend) (storage.PlanRecord, TargetPreflightMetrics) {
	started := time.Now()
	metrics := TargetPreflightMetrics{Backend: plan.Backend}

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
	for i, op := range plan.Operations {
		if !isPreflightEligibleOp(op) {
			continue
		}
		if err := ctx.Err(); err != nil {
			if !unavailable {
				plan = appendTargetCheckWarning(plan)
				unavailable = true
			}
			metrics.addSkip(classifyPreflightError(err), countPreflightEligibleOps(plan.Operations[i:]))
			break
		}
		parent, err := inspectTargetParent(ctx, be, plan.Backend, op.DstParentRef, parentCache, dirCache)
		if err != nil {
			reason := classifyPreflightError(err)
			if !unavailable {
				plan = appendTargetCheckWarning(plan)
				unavailable = true
			}
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				metrics.addSkip(reason, countPreflightEligibleOps(plan.Operations[i:]))
				break
			}
			// Isolate single-directory failures (e.g. permission denied or
			// temporary directory unavailability) so other readable targets in
			// the same plan are still checked.
			metrics.addSkip(reason, 1)
			continue
		}
		metrics.CheckedOps++
		if parent.missing {
			continue
		}
		if parent.blocked != nil {
			target := parent.blockedPath
			plan = appendBlockingTargetConflict(plan, op, "TARGET_PARENT_IS_FILE", target, fmt.Sprintf("目标目录路径被现有文件占用：%s", target))
			metrics.Conflicts++
			continue
		}
		if entry, exists := parent.entryIndex[targetNameKey(plan.Backend, op.DstName)]; exists {
			occupantKey := backendRefKey(plan.Backend, entry.BackendRef)
			if occupantKey != "" {
				if seq, planned := sourceSeq[occupantKey]; planned && seq < op.Seq {
					continue // This item is moved away by an earlier operation.
				}
			}
			code := "TARGET_EXISTS_FILE"
			if entry.Kind == "dir" {
				code = "TARGET_EXISTS_DIR"
			}
			target := joinTargetPath(plan.Backend, op.DstParentRef, op.DstName)
			plan = appendBlockingTargetConflict(plan, op, code, target, fmt.Sprintf("目标路径已存在，请调整目标或先移走现有项目：%s", target))
			metrics.Conflicts++
		}
	}
	metrics.Elapsed = time.Since(started)
	metrics.ElapsedMs = metrics.Elapsed.Milliseconds()
	return plan, metrics
}

func classifyPreflightError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, fs.ErrPermission) || os.IsPermission(err):
		return "permission_denied"
	default:
		return "dir_unavailable"
	}
}

func inspectTargetParent(ctx context.Context, be adapter.Backend, backend string, ref storage.BackendRef, parentCache map[string]targetParentProbe, dirCache map[string][]adapter.Entry) (targetParentProbe, error) {
	if backend != "p115" {
		key := backendRefKey(backend, ref)
		if cached, ok := parentCache[key]; ok {
			return cached, cached.err
		}
		entry, exists, err := be.Stat(ctx, ref)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				parentCache[key] = targetParentProbe{err: err, errReason: classifyPreflightError(err)}
			}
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
			if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				parentCache[key] = targetParentProbe{err: err, errReason: classifyPreflightError(err)}
			}
			return targetParentProbe{}, err
		}
		probe := targetParentProbe{entries: entries, entryIndex: indexTargetEntries(backend, entries)}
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
		return cached, cached.err
	}
	curCID := rootCID
	var walked []string
	if parentRel != "" && parentRel != "." {
		for _, segment := range strings.Split(parentRel, "/") {
			entries, err := listP115Dir(ctx, be, curCID, dirCache)
			if err != nil {
				if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
					parentCache[cacheKey] = targetParentProbe{err: err, errReason: classifyPreflightError(err)}
				}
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
		if ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			parentCache[cacheKey] = targetParentProbe{err: err, errReason: classifyPreflightError(err)}
		}
		return targetParentProbe{}, err
	}
	probe := targetParentProbe{entries: entries, entryIndex: indexTargetEntries(backend, entries)}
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

func targetNameKey(backend, name string) string {
	if backend == "local" && runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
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
