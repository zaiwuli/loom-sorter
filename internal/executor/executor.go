package executor

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/events"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// LoomCircuitChecker allows Executor to check Loom's 115 risk status before each 115 wave (H-05).
type LoomCircuitChecker interface {
	IsLoomCircuitOpen(ctx context.Context) (open bool, reopenAt string)
}

// ControlSignal manages live pause/resume/abort of an active Run.
type ControlSignal struct {
	mu      sync.Mutex
	paused  bool
	aborted bool
	cond    *sync.Cond
}

func newControlSignal() *ControlSignal {
	cs := &ControlSignal{}
	cs.cond = sync.NewCond(&cs.mu)
	return cs
}

func (c *ControlSignal) Pause() {
	c.mu.Lock()
	c.paused = true
	c.mu.Unlock()
}

func (c *ControlSignal) Resume() {
	c.mu.Lock()
	c.paused = false
	c.cond.Broadcast()
	c.mu.Unlock()
}

func (c *ControlSignal) Abort() {
	c.mu.Lock()
	c.aborted = true
	c.paused = false
	c.cond.Broadcast()
	c.mu.Unlock()
}

// WaitIfPausedCtx waits until resumed/aborted or ctx expires. The ctx expiry
// is broadcast into the cond wait so a paused run can be bounded by the
// caller's timeout (e.g. the 10-minute auto_safe execution budget) instead
// of blocking forever awaiting a manual resume.
func (c *ControlSignal) WaitIfPausedCtx(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			c.mu.Lock()
			c.cond.Broadcast()
			c.mu.Unlock()
		case <-done:
		}
	}()
	defer close(done)
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.paused && !c.aborted && ctx.Err() == nil {
		c.cond.Wait()
	}
	return c.aborted || ctx.Err() != nil
}

func (c *ControlSignal) IsAborted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.aborted
}

// Executor runs approved Plans with WAL journaling, Canary gating, wave pacing, and crash recovery.
type Executor struct {
	Store        *storage.Store
	Bus          *events.Bus
	LoomChecker  LoomCircuitChecker
	WaveSleep    time.Duration // default 30s for p115 (overridable in tests)
	EmptySpacing time.Duration // default 650ms for p115 rmdir_empty (S-SAF-12)
	// OnRunFinished, when set, is invoked after every Execute that produced
	// a run record (success or failure). Used for Loom-forwarded notifications.
	OnRunFinished func(run storage.RunRecord, plan storage.PlanRecord)
	// OnRunPaused, when set, is invoked when a run pauses for risk-control
	// circuit reasons (wave-boundary circuit check or fatal risk errors).
	OnRunPaused func(run storage.RunRecord, reason string)

	rootLocksMu sync.Mutex
	rootLocks   map[string]*sync.Mutex

	ctrlMu   sync.Mutex
	controls map[string]*ControlSignal
}

// New creates a new Executor with specification defaults.
func New(store *storage.Store, bus *events.Bus, checker LoomCircuitChecker) *Executor {
	return &Executor{
		Store:        store,
		Bus:          bus,
		LoomChecker:  checker,
		WaveSleep:    30 * time.Second,
		EmptySpacing: 650 * time.Millisecond,
		rootLocks:    map[string]*sync.Mutex{},
		controls:     map[string]*ControlSignal{},
	}
}

func (e *Executor) lockForRoot(backend, libraryRoot string) *sync.Mutex {
	key := backend + "::" + libraryRoot
	e.rootLocksMu.Lock()
	defer e.rootLocksMu.Unlock()
	if m, ok := e.rootLocks[key]; ok {
		return m
	}
	m := &sync.Mutex{}
	e.rootLocks[key] = m
	return m
}

func (e *Executor) PauseRun(runID string) bool {
	e.ctrlMu.Lock()
	cs, ok := e.controls[runID]
	e.ctrlMu.Unlock()
	if ok {
		cs.Pause()
	}
	return ok
}

func (e *Executor) ResumeRun(runID string) bool {
	e.ctrlMu.Lock()
	cs, ok := e.controls[runID]
	e.ctrlMu.Unlock()
	if ok {
		cs.Resume()
	}
	return ok
}

func (e *Executor) AbortRun(runID string) bool {
	e.ctrlMu.Lock()
	cs, ok := e.controls[runID]
	e.ctrlMu.Unlock()
	if ok {
		cs.Abort()
	}
	return ok
}

// RecoverInterruptedRuns implements S-SAF-14: resolves unclosed WAL intents after a crash.
func (e *Executor) RecoverInterruptedRuns(ctx context.Context, backends map[string]adapter.Backend) (int, error) {
	runs, err := e.Store.ListRuns(100)
	if err != nil {
		return 0, err
	}
	recovered := 0
	for _, r := range runs {
		if r.Status != "running" && r.Status != "paused" {
			continue
		}
		entries, err := e.Store.ReadJournal(r.ID)
		if err != nil {
			continue
		}
		latest := storage.LatestJournalBySeq(entries)
		be := backends[r.Backend]
		for _, ent := range latest {
			if ent.Phase != "intent" {
				continue
			}
			// Probe actual state to classify as applied or failed.
			resolvedPhase := "failed"
			var actual *storage.JournalRef
			var jErr *storage.JournalErr
			if be != nil && ent.Dst.Parent != "" && ent.Dst.Name != "" && (r.Backend == "local" || r.Backend == "cd2") {
				dstPath := filepath.Join(ent.Dst.Parent, ent.Dst.Name)
				if r.Backend == "cd2" {
					dstPath = path.Join(ent.Dst.Parent, ent.Dst.Name)
				}
				switch ent.Op {
				case "move", "rename", "move_rename", "merge_into", "trash", "quarantine":
					if _, dstExists, dstErr := be.Stat(ctx, storage.BackendRef{Path: dstPath}); dstErr == nil && dstExists && ent.Src.Ref != "" {
						if _, srcExists, srcErr := be.Stat(ctx, storage.BackendRef{Path: ent.Src.Ref}); srcErr == nil && !srcExists {
							resolvedPhase = "applied"
							actual = &storage.JournalRef{Ref: dstPath, Parent: ent.Dst.Parent, Name: ent.Dst.Name}
						}
					}
				case "mkdir":
					if st, dstExists, dstErr := be.Stat(ctx, storage.BackendRef{Path: dstPath}); dstErr == nil && dstExists && st.Kind == "dir" {
						resolvedPhase = "applied"
						actual = &storage.JournalRef{Ref: dstPath, Parent: ent.Dst.Parent, Name: ent.Dst.Name}
					}
				}
			}
			if resolvedPhase == "failed" {
				jErr = &storage.JournalErr{Code: "CRASH_RECOVERY_UNCONFIRMED", Message: "unclosed intent during crash recovery", Uncertain: true}
			}
			_ = e.Store.AppendJournal(storage.JournalEntry{
				Run:        r.ID,
				Seq:        ent.Seq,
				Phase:      resolvedPhase,
				Op:         ent.Op,
				Backend:    ent.Backend,
				Src:        ent.Src,
				Dst:        ent.Dst,
				Pre:        ent.Pre,
				Actual:     actual,
				Reversible: ent.Reversible,
				Err:        jErr,
			})
		}
		r.Status = "interrupted"
		r.PauseReason = "CRASH_RECOVERED"
		r.EndedAt = id.NowUTC()
		_ = e.Store.SaveRun(r)
		_ = e.Store.UpdatePlanStatus(r.PlanID, "interrupted", "", "")
		recovered++
	}
	return recovered, nil
}

// Execute runs an already-approved Plan synchronously (callers may launch in a goroutine).
func (e *Executor) Execute(ctx context.Context, plan storage.PlanRecord, be adapter.Backend) (storage.RunRecord, error) {
	run, err := e.executeInternal(ctx, plan, be)
	if e.OnRunFinished != nil {
		if run.ID == "" && err != nil {
			// Pre-run failures (not approved / blocking conflicts / root busy)
			// must not be silent: synthesize a failed record for the hook so
			// operators still get notified through Loom.
			run = storage.RunRecord{
				PlanID:      plan.ID,
				Backend:     plan.Backend,
				Status:      "failed",
				PauseReason: err.Error(),
			}
		}
		e.OnRunFinished(run, plan)
	}
	return run, err
}

func (e *Executor) executeInternal(ctx context.Context, plan storage.PlanRecord, be adapter.Backend) (storage.RunRecord, error) {
	if plan.Status != "approved" {
		return storage.RunRecord{}, errors.New("PLAN_NOT_APPROVED: S-SAF-01 requires an approved plan")
	}
	if plan.Stats.BlockingConflicts > 0 {
		return storage.RunRecord{}, errors.New("PLAN_HAS_BLOCKING_CONFLICTS")
	}

	rootMu := e.lockForRoot(plan.Backend, plan.LibraryRoot)
	if !rootMu.TryLock() {
		return storage.RunRecord{}, errors.New("LIBRARY_ROOT_BUSY: S-ARC-06 allows at most 1 active write Run per root")
	}
	defer rootMu.Unlock()

	totalWaves := 0
	for _, op := range plan.Operations {
		if op.Wave > totalWaves {
			totalWaves = op.Wave
		}
	}

	run := storage.RunRecord{
		ID:          id.NewULID(),
		PlanID:      plan.ID,
		Kind:        plan.Kind,
		Backend:     plan.Backend,
		LibraryRoot: plan.LibraryRoot,
		Status:      "running",
		StartedAt:   id.NowUTC(),
		Counters: storage.RunCounters{
			Total:      len(plan.Operations),
			TotalWaves: totalWaves,
		},
	}
	if err := e.Store.SaveRun(run); err != nil {
		return run, err
	}
	_ = e.Store.UpdatePlanStatus(plan.ID, "running", "", "")

	cs := newControlSignal()
	e.ctrlMu.Lock()
	e.controls[run.ID] = cs
	e.ctrlMu.Unlock()
	defer func() {
		e.ctrlMu.Lock()
		delete(e.controls, run.ID)
		e.ctrlMu.Unlock()
	}()

	e.publish("run.started", run)

	dirRefCache := map[string]storage.BackendRef{}
	var newIndexEntries []storage.LibraryIndexEntry
	emptyProbes := 0
	currentWave := 0
	waveOps := 0
	waveStale := 0
	// canaryAckFailed records how many wave-1 failures the user had already
	// acknowledged by resuming after a fatal-risk pause. The canary gate
	// only re-pauses for failures BEYOND that count, so acknowledging a
	// fatal risk error does not permanently disable canary protection for
	// later non-fatal failures in the same wave.
	canaryAckFailed := 0

	for _, op := range plan.Operations {
		if cs.IsAborted() || ctx.Err() != nil {
			run.Status = "aborted"
			break
		}
		if cs.WaitIfPausedCtx(ctx) {
			run.Status = "aborted"
			break
		}

		// Wave transition logic (S-SAF-10 Canary, S-SAF-11 Wave Sleep, H-05 Loom Circuit Check)
		if op.Wave != currentWave {
			// Finish Canary check after Wave 1
			if currentWave == 1 {
				run.CanaryResult.Passed = run.CanaryResult.Failed == 0 || run.CanaryResult.Failed <= canaryAckFailed
				if !run.CanaryResult.Passed {
					run.Status = "paused"
					run.PauseReason = "CANARY_FAILED"
					run.CanaryResult.Reason = fmt.Sprintf("canary wave failed %d/%d ops", run.CanaryResult.Failed, run.CanaryResult.Total)
					cs.Pause()
					_ = e.Store.SaveRun(run)
					e.publish("run.paused", run)
					if e.OnRunPaused != nil {
						e.OnRunPaused(run, run.PauseReason)
					}
					if cs.WaitIfPausedCtx(ctx) {
						run.Status = "aborted"
						break
					}
					run.Status = "running"
					run.PauseReason = ""
					canaryAckFailed = run.CanaryResult.Failed
				}
			}
			// Inter-wave sleep on 115 / CD2 cloud backends (S-SAF-11)
			if currentWave > 0 && (plan.Backend == "p115" || plan.Backend == "cd2") && e.WaveSleep > 0 {
				select {
				case <-time.After(e.WaveSleep):
				case <-ctx.Done():
					run.Status = "aborted"
				}
				if run.Status == "aborted" {
					break
				}
			}
			// H-05: Query Loom 115 circuit before each 115 wave
			if plan.Backend == "p115" && e.LoomChecker != nil {
				if open, reopenAt := e.LoomChecker.IsLoomCircuitOpen(ctx); open {
					run.Status = "paused"
					run.PauseReason = "LOOM_CIRCUIT_OPEN:" + reopenAt
					cs.Pause()
					_ = e.Store.SaveRun(run)
					e.publish("run.paused", run)
					if e.OnRunPaused != nil {
						e.OnRunPaused(run, run.PauseReason)
					}
					if cs.WaitIfPausedCtx(ctx) {
						run.Status = "aborted"
						break
					}
					run.Status = "running"
					run.PauseReason = ""
				}
			}
			currentWave = op.Wave
			run.Counters.CurrentWave = currentWave
			waveOps = 0
			waveStale = 0
		}

		waveOps++
		if currentWave == 1 {
			run.CanaryResult.Total++
		}

		// Resolve trash run_id placeholder in target path (S-SAF-07)
		effOp := resolveTrashRunPath(op, run.ID)

		// WAL Step 1: Write intent + fsync BEFORE executing (S-SAF-08)
		intent := storage.JournalEntry{
			Run:        run.ID,
			Seq:        effOp.Seq,
			Phase:      "intent",
			Op:         effOp.OpType,
			Backend:    plan.Backend,
			Src:        storage.JournalRef{Ref: effOp.SrcRef.RefString(), Parent: effOp.SrcRef.ParentCID, Name: effOp.Inverse.Name},
			Dst:        storage.JournalRef{Parent: effOp.DstParentRef.RefString(), Name: effOp.DstName},
			Pre:        effOp.Precondition,
			Reversible: effOp.Reversible,
		}
		if err := e.Store.AppendJournal(intent); err != nil {
			run.Counters.Failed++
			run.Status = "aborted"
			run.PauseReason = "JOURNAL_WRITE_FAILED"
			break
		}

		// Execute single operation with precondition verification
		phase, actual, resolvedDstParent, opErr := e.executeOne(ctx, be, plan.LibraryRoot, effOp, dirRefCache, &emptyProbes)

		// WAL Step 2: Record terminal outcome (applied | failed | skipped)
		terminalDst := intent.Dst
		if resolvedDstParent != "" {
			terminalDst.Parent = resolvedDstParent
		}
		var jErr *storage.JournalErr
		if opErr != nil {
			jErr = &storage.JournalErr{Code: classifyErrCode(opErr), Message: sanitizeErrorMsg(opErr.Error()), Uncertain: journalUncertain(opErr)}
		}
		if jSaveErr := e.Store.AppendJournal(storage.JournalEntry{
			Run:        run.ID,
			Seq:        effOp.Seq,
			Phase:      phase,
			Op:         effOp.OpType,
			Backend:    plan.Backend,
			Src:        intent.Src,
			Dst:        terminalDst,
			Pre:        effOp.Precondition,
			Actual:     actual,
			Reversible: effOp.Reversible,
			Err:        jErr,
		}); jSaveErr != nil {
			run.Status = "persistence_failed"
			run.EndedAt = id.NowUTC()
			_ = e.Store.SaveRun(run)
			_ = e.Store.UpdatePlanStatus(plan.ID, run.Status, "", "")
			e.publish("run.finished", run)
			return run, fmt.Errorf("persist journal seq=%d: %w", effOp.Seq, jSaveErr)
		}

		stopAfterSwitch := false
		switch phase {
		case "applied":
			run.Counters.Applied++
			run.Counters.Verified++
			if currentWave == 1 {
				run.CanaryResult.Applied++
			}
			if effOp.OpType == "rmdir_empty" {
				run.Counters.EmptyCleaned++
			}
			if effOp.Precondition.SHA1 != "" && actual != nil && (effOp.OpType == "move" || effOp.OpType == "rename" || effOp.OpType == "move_rename") {
				newIndexEntries = append(newIndexEntries, storage.LibraryIndexEntry{
					Backend:     plan.Backend,
					LibraryRoot: plan.LibraryRoot,
					SHA1:        effOp.Precondition.SHA1,
					Size:        effOp.Precondition.Size,
					Ref:         actual.Ref,
					Name:        actual.Name,
					UpdatedAt:   id.NowUTC(),
				})
			}
		case "skipped":
			run.Counters.Skipped++
			if opErr != nil && strings.Contains(opErr.Error(), "STALE_PRECONDITION") {
				run.Counters.Stale++
				waveStale++
			}
		case "failed":
			run.Counters.Failed++
			if currentWave == 1 {
				run.CanaryResult.Failed++
			}
			// Fatal 115 risk errors stop the run cleanly for ANY op type
			// (previously only rmdir_empty, and the break only exited the
			// switch, so the loop kept hammering a dying backend).
			if adapter.IsFatalRiskError(opErr) {
				run.Status = "paused"
				if effOp.OpType == "rmdir_empty" {
					run.PauseReason = "P115_RISK_STOPPED_EMPTY_CLEANUP"
				} else {
					run.PauseReason = "P115_RISK_STOPPED"
				}
				cs.Pause()
				_ = e.Store.SaveRun(run)
				e.publish("run.paused", run)
				if e.OnRunPaused != nil {
					e.OnRunPaused(run, run.PauseReason)
				}
				if cs.WaitIfPausedCtx(ctx) {
					run.Status = "aborted"
					stopAfterSwitch = true
				} else {
					run.Status = "running"
					run.PauseReason = ""
					canaryAckFailed = run.CanaryResult.Failed
				}
			}
		}
		if stopAfterSwitch {
			break
		}

		// S-SAF-10: Canary immediate pause on first failure (unless the user
		// already acknowledged exactly these failures via a fatal-risk resume).
		if currentWave == 1 && run.CanaryResult.Failed > canaryAckFailed {
			run.Status = "paused"
			run.PauseReason = "CANARY_FAILED"
			run.CanaryResult.Passed = false
			run.CanaryResult.Reason = fmt.Sprintf("canary failed at seq %d", effOp.Seq)
			cs.Pause()
			_ = e.Store.SaveRun(run)
			e.publish("run.paused", run)
			if e.OnRunPaused != nil {
				e.OnRunPaused(run, run.PauseReason)
			}
			if cs.WaitIfPausedCtx(ctx) {
				run.Status = "aborted"
				break
			}
			run.Status = "running"
			run.PauseReason = ""
			canaryAckFailed = run.CanaryResult.Failed
		}

		// S-SAF-13: Auto-pause if STALE_PRECONDITION ratio >= 5% in wave (min sample 10 ops)
		if waveOps >= 10 && float64(waveStale)/float64(waveOps) >= 0.05 {
			run.Status = "paused"
			run.PauseReason = "STALE_PRECONDITION_THRESHOLD"
			cs.Pause()
			_ = e.Store.SaveRun(run)
			e.publish("run.paused", run)
			if e.OnRunPaused != nil {
				e.OnRunPaused(run, run.PauseReason)
			}
			if cs.WaitIfPausedCtx(ctx) {
				run.Status = "aborted"
				break
			}
			run.Status = "running"
			run.PauseReason = ""
			waveStale = 0
		}

		if run.Counters.Applied%5 == 0 || phase == "failed" {
			_ = e.Store.SaveRun(run)
			e.publish("run.progress", run)
		}
	}

	if currentWave == 1 && run.CanaryResult.Failed == 0 {
		run.CanaryResult.Passed = true
	}

	// Incremental LibraryIndex update (S-SAF-15)
	if len(newIndexEntries) > 0 {
		if idxErr := e.Store.UpsertLibraryIndex(newIndexEntries); idxErr != nil {
			run.Status = "persistence_failed"
		}
	}

	if run.Status == "running" {
		if run.Counters.Failed > 0 {
			run.Status = "partial"
		} else {
			run.Status = "completed"
		}
	}
	run.EndedAt = id.NowUTC()
	if saveErr := e.Store.SaveRun(run); saveErr != nil {
		return run, fmt.Errorf("save run %s: %w", run.ID, saveErr)
	}
	if planErr := e.Store.UpdatePlanStatus(plan.ID, run.Status, "", ""); planErr != nil {
		return run, fmt.Errorf("update plan status %s: %w", plan.ID, planErr)
	}
	e.publish("run.finished", run)
	return run, nil
}

func (e *Executor) executeOne(ctx context.Context, be adapter.Backend, libraryRoot string, op storage.PlanOperation, dirCache map[string]storage.BackendRef, emptyProbes *int) (string, *storage.JournalRef, string, error) {
	switch op.OpType {
	case "mkdir":
		rootRef := storage.BackendRef{Path: libraryRoot}
		parentStr := libraryRoot
		resolvedParent := ""
		if be.Kind() == "p115" {
			rootRef = storage.BackendRef{FID: strings.TrimPrefix(strings.TrimPrefix(libraryRoot, "cid:"), "fid:")}
			if rootRef.FID != "" {
				resolvedParent = rootRef.RefString()
			}
		}
		if op.RuleID == "rollback" {
			if be.Kind() == "p115" && op.DstParentRef.FID != "" {
				rootRef = op.DstParentRef
				parentStr = op.DstParentRef.RefString()
				resolvedParent = parentStr
			} else if be.Kind() != "p115" && op.DstParentRef.Path != "" {
				rootRef = op.DstParentRef
				parentStr = op.DstParentRef.Path
			}
		}
		ref, err := be.EnsureDir(ctx, rootRef, op.DstName)
		if err != nil {
			return "failed", nil, resolvedParent, err
		}
		dirCache[op.DstName] = ref
		actual := &storage.JournalRef{Ref: ref.RefString(), Parent: parentStr, Name: op.DstName}
		return "applied", actual, resolvedParent, nil

	case "move", "rename", "move_rename", "merge_into", "trash", "quarantine":
		// Verify precondition (exists & size match for files)
		st, exists, err := be.Stat(ctx, op.SrcRef)
		if err != nil {
			return "failed", nil, "", err
		}
		if !exists {
			return "skipped", nil, "", errors.New("STALE_PRECONDITION: source no longer exists")
		}
		if st.Kind == "file" && op.Precondition.Size > 0 && st.Size != op.Precondition.Size {
			return "skipped", nil, "", fmt.Errorf("STALE_PRECONDITION: size drift %d != %d", st.Size, op.Precondition.Size)
		}

		dstParent := op.DstParentRef
		resolvedParent := ""
		if be.Kind() == "p115" {
			if dstParent.FID == "" {
				rootCID := strings.TrimPrefix(strings.TrimPrefix(libraryRoot, "cid:"), "fid:")
				if dstParent.Path == "" {
					if rootCID != "" {
						dstParent = storage.BackendRef{FID: rootCID}
					}
				} else if cached, ok := dirCache[dstParent.Path]; ok {
					dstParent = cached
				} else {
					rootRef := storage.BackendRef{FID: rootCID}
					if ensured, err := be.EnsureDir(ctx, rootRef, dstParent.Path); err == nil {
						dirCache[dstParent.Path] = ensured
						dstParent = ensured
					} else {
						return "failed", nil, "", err
					}
				}
			}
			if dstParent.FID != "" {
				resolvedParent = dstParent.RefString()
			}
		}
		res, err := be.MoveRename(ctx, op.SrcRef, dstParent, op.DstName)
		if err != nil {
			return "failed", nil, resolvedParent, err
		}
		return "applied", &res.Actual, resolvedParent, nil

	case "rmdir_empty":
		if be.Kind() == "p115" || be.Kind() == "cd2" {
			// S-SAF-12: max 20 probes per batch + >= 650ms spacing on 115/CD2
			if *emptyProbes >= 20 {
				return "skipped", nil, "", errors.New("EMPTY_CLEANUP_BATCH_LIMIT_20")
			}
			if *emptyProbes > 0 && e.EmptySpacing > 0 {
				time.Sleep(e.EmptySpacing)
			}
			*emptyProbes++
		}
		if err := be.DeleteEmptyDir(ctx, op.SrcRef); err != nil {
			if strings.Contains(err.Error(), "DIR_NOT_EMPTY") {
				return "skipped", nil, "", errors.New("STALE_PRECONDITION: directory not empty")
			}
			return "failed", nil, "", err
		}
		return "applied", &storage.JournalRef{Ref: op.SrcRef.RefString(), Name: op.DstName}, "", nil

	case "purge":
		if err := be.Purge(ctx, op.SrcRef); err != nil {
			return "failed", nil, "", err
		}
		return "applied", &storage.JournalRef{Ref: op.SrcRef.RefString(), Name: op.DstName}, "", nil

	default:
		return "failed", nil, "", fmt.Errorf("UNSUPPORTED_OP_TYPE: %s", op.OpType)
	}
}

func resolveTrashRunPath(op storage.PlanOperation, runID string) storage.PlanOperation {
	if op.OpType == "trash" || (op.OpType == "mkdir" && strings.Contains(op.DstName, ".sorter-trash/pending")) {
		op.DstName = strings.Replace(op.DstName, ".sorter-trash/pending", path.Join(".sorter-trash", runID), 1)
		op.DstParentRef.Path = strings.Replace(op.DstParentRef.Path, ".sorter-trash"+string(filepath.Separator)+"pending", filepath.Join(".sorter-trash", runID), 1)
		op.DstParentRef.Path = strings.Replace(op.DstParentRef.Path, ".sorter-trash/pending", path.Join(".sorter-trash", runID), 1)
	}
	return op
}

func classifyErrCode(err error) string {
	// Structured path first: preserves codes that only exist on the
	// Loom-hosted link contract (REMOTE_COOLDOWN, LOOM_LINK_TIMEOUT, ...).
	var aErr *adapter.AdapterError
	if errors.As(err, &aErr) && aErr.Code != "" {
		return aErr.Code
	}
	if errors.Is(err, adapter.ErrCooldownActive) {
		return "REMOTE_COOLDOWN"
	}
	msg := err.Error()
	for _, code := range []string{"STALE_PRECONDITION", "REMOTE_CIRCUIT_OPEN", "REQUEST_BUDGET_EXCEEDED", "TARGET_EXISTS", "DIR_NOT_EMPTY", "EMPTY_CLEANUP_BATCH_LIMIT_20"} {
		if strings.Contains(msg, code) {
			return code
		}
	}
	return "EXEC_ERROR"
}

// journalUncertain reports whether the failed write may have been applied
// remotely despite the error (transport timeouts, partial multi-step ops).
func journalUncertain(err error) bool {
	var aErr *adapter.AdapterError
	if errors.As(err, &aErr) {
		return aErr.Uncertain
	}
	return false
}

func sanitizeErrorMsg(msg string) string {
	if len(msg) > 300 {
		return msg[:300]
	}
	return msg
}

func (e *Executor) publish(ev string, payload any) {
	if e.Bus != nil {
		e.Bus.Publish(ev, payload)
	}
}
