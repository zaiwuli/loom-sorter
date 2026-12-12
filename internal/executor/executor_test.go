package executor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type scriptedBackend struct{}

func (scriptedBackend) Kind() string { return "p115" }
func (scriptedBackend) ListDir(_ context.Context, _ storage.BackendRef) ([]adapter.Entry, error) {
	return nil, nil
}
func (scriptedBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	if ref.FID == "" {
		return adapter.Entry{}, false, nil
	}
	return adapter.Entry{
		StableKey:  "p115:" + ref.FID,
		BackendRef: storage.BackendRef{FID: ref.FID, ParentCID: ref.ParentCID},
		Name:       ref.FID + ".zip",
		Kind:       "file",
	}, true, nil
}
func (scriptedBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (scriptedBackend) MoveRename(_ context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (adapter.OpResult, error) {
	switch src.FID {
	case "f1":
		return adapter.OpResult{}, &adapter.AdapterError{Code: "REMOTE_CIRCUIT_OPEN", Step: "WAF"}
	case "f2":
		return adapter.OpResult{}, errors.New("generic boom")
	default:
		return adapter.OpResult{Actual: storage.JournalRef{
			Ref: "fid:" + src.FID, Parent: "fid:" + dstParent.FID, Name: dstName,
		}}, nil
	}
}
func (scriptedBackend) DeleteEmptyDir(_ context.Context, _ storage.BackendRef) error { return nil }
func (scriptedBackend) Purge(_ context.Context, _ storage.BackendRef) error          { return nil }
func (scriptedBackend) ComputeSHA1(_ context.Context, _ storage.BackendRef) (string, error) {
	return "", nil
}

func moveOp(seq int, fid, name string) storage.PlanOperation {
	return storage.PlanOperation{
		Seq:          seq,
		OpType:       "move",
		SrcRef:       storage.BackendRef{FID: fid, ParentCID: "100"},
		DstParentRef: storage.BackendRef{FID: "200"},
		DstName:      name,
		Precondition: storage.JournalPre{Exists: true},
		Inverse:      storage.JournalRef{Ref: "fid:" + fid, Parent: "fid:100", Name: name},
		Reversible:   true,
		Wave:         1,
	}
}

// TestCanaryAckSeparation verifies that acknowledging a fatal-risk pause
// does not permanently disable the wave-1 canary gate: a later non-fatal
// failure in the same wave must pause again with CANARY_FAILED.
func TestCanaryAckSeparation(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exec := New(store, nil, nil)
	exec.WaveSleep = 0

	plan := storage.PlanRecord{
		ID: "plan1", Backend: "p115", LibraryRoot: "100", Status: "approved",
		Operations: []storage.PlanOperation{
			moveOp(1, "f1", "a.zip"),
			moveOp(2, "f2", "b.zip"),
			moveOp(3, "f3", "c.zip"),
		},
	}
	if err := store.SavePlan(plan); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = exec.Execute(context.Background(), plan, scriptedBackend{})
	}()

	controlFor := func() *ControlSignal {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			exec.ctrlMu.Lock()
			for _, cs := range exec.controls {
				exec.ctrlMu.Unlock()
				return cs
			}
			exec.ctrlMu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
		return nil
	}
	cs := controlFor()
	if cs == nil {
		t.Fatal("executor control signal never registered")
	}
	// The run ID is the controls key.
	var runID string
	exec.ctrlMu.Lock()
	for id := range exec.controls {
		runID = id
	}
	exec.ctrlMu.Unlock()

	waitReason := func(prefix string) storage.RunRecord {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			run, ok, _ := store.GetRun(runID)
			if ok && run.Status == "paused" && strings.HasPrefix(run.PauseReason, prefix) {
				return run
			}
			time.Sleep(20 * time.Millisecond)
		}
		run, _, _ := store.GetRun(runID)
		t.Fatalf("run never paused with %q (last status=%q reason=%q)", prefix, run.Status, run.PauseReason)
		return run
	}

	// 1) Fatal risk pause on f1, user resumes (acknowledges 1 failure).
	waitReason("P115_RISK_STOPPED")
	cs.Resume()

	// 2) f2 fails non-fatally in wave 1: canary must pause AGAIN.
	waitReason("CANARY_FAILED")
	cs.Resume()

	<-done
	run, ok, _ := store.GetRun(runID)
	if !ok {
		t.Fatal("run not found after completion")
	}
	if run.Status != "partial" || run.Counters.Failed != 2 || run.Counters.Applied != 1 {
		t.Fatalf("expected partial run failed=2 applied=1, got status=%s counters=%+v", run.Status, run.Counters)
	}
}

type captureP115Backend struct {
	ensuredCID string
	moveErr    error
	lastDst    storage.BackendRef
}

func (c *captureP115Backend) Kind() string { return "p115" }
func (c *captureP115Backend) ListDir(_ context.Context, _ storage.BackendRef) ([]adapter.Entry, error) {
	return nil, nil
}
func (c *captureP115Backend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	return adapter.Entry{
		StableKey:  "p115:" + ref.FID,
		BackendRef: ref,
		Name:       "a.mp4",
		Kind:       "file",
	}, true, nil
}
func (c *captureP115Backend) EnsureDir(_ context.Context, _ storage.BackendRef, _ string) (storage.BackendRef, error) {
	return storage.BackendRef{FID: c.ensuredCID}, nil
}
func (c *captureP115Backend) MoveRename(_ context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (adapter.OpResult, error) {
	c.lastDst = dstParent
	if c.moveErr != nil {
		return adapter.OpResult{}, c.moveErr
	}
	return adapter.OpResult{Actual: storage.JournalRef{
		Ref: "fid:" + src.FID, Parent: "fid:" + dstParent.FID, Name: dstName,
	}}, nil
}
func (c *captureP115Backend) DeleteEmptyDir(_ context.Context, _ storage.BackendRef) error { return nil }
func (c *captureP115Backend) Purge(_ context.Context, _ storage.BackendRef) error          { return nil }
func (c *captureP115Backend) ComputeSHA1(_ context.Context, _ storage.BackendRef) (string, error) {
	return "", nil
}

func TestP115RootMoveAndUncertainDstParent(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exec := New(store, nil, nil)
	exec.WaveSleep = 0

	// 1) Root-targeted move (empty DstParentRef.FID and Path) resolves to libraryRoot CID.
	beRoot := &captureP115Backend{}
	plan1 := storage.PlanRecord{
		ID: "plan-root", Backend: "p115", LibraryRoot: "cid:900", Status: "approved",
		Operations: []storage.PlanOperation{{
			Seq:          1,
			OpType:       "move",
			SrcRef:       storage.BackendRef{FID: "f1", ParentCID: "100"},
			DstParentRef: storage.BackendRef{ParentCID: "cid:900"},
			DstName:      "a.mp4",
			Precondition: storage.JournalPre{Exists: true},
			Inverse:      storage.JournalRef{Ref: "fid:f1", Parent: "fid:100", Name: "a.mp4"},
			Reversible:   true,
			Wave:         1,
		}},
	}
	if err := store.SavePlan(plan1); err != nil {
		t.Fatal(err)
	}
	run1, err := exec.Execute(context.Background(), plan1, beRoot)
	if err != nil {
		t.Fatal(err)
	}
	if beRoot.lastDst.FID != "900" {
		t.Fatalf("expected root move dstParent.FID=900, got %+v", beRoot.lastDst)
	}
	if run1.Counters.Applied != 1 {
		t.Fatalf("expected 1 applied op, got %+v", run1.Counters)
	}

	// 2) Uncertain failure after EnsureDir carries resolved Dst.Parent CID into terminal journal entry.
	beUnc := &captureP115Backend{
		ensuredCID: "777",
		moveErr:    &adapter.AdapterError{Code: "MOVE_RENAME_PARTIAL", Message: "rename failed", Uncertain: true},
	}
	plan2 := storage.PlanRecord{
		ID: "plan-unc", Backend: "p115", LibraryRoot: "cid:900", Status: "approved",
		Operations: []storage.PlanOperation{{
			Seq:          1,
			OpType:       "move_rename",
			SrcRef:       storage.BackendRef{FID: "f2", ParentCID: "100"},
			DstParentRef: storage.BackendRef{Path: "Movies/2024", ParentCID: "cid:900"},
			DstName:      "b.mp4",
			Precondition: storage.JournalPre{Exists: true},
			Inverse:      storage.JournalRef{Ref: "fid:f2", Parent: "fid:100", Name: "a.mp4"},
			Reversible:   true,
			Wave:         2,
		}},
	}
	if err := store.SavePlan(plan2); err != nil {
		t.Fatal(err)
	}
	run2, err := exec.Execute(context.Background(), plan2, beUnc)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.ReadJournal(run2.ID)
	if err != nil {
		t.Fatal(err)
	}
	latest := storage.LatestJournalBySeq(entries)
	if len(latest) != 1 || latest[0].Phase != "failed" || latest[0].Dst.Parent != "fid:777" {
		t.Fatalf("expected terminal failed entry with Dst.Parent=fid:777, got %+v", latest)
	}
}

type mapLocalBackend struct {
	files map[string]adapter.Entry
}

func (m *mapLocalBackend) Kind() string { return "local" }
func (m *mapLocalBackend) ListDir(_ context.Context, _ storage.BackendRef) ([]adapter.Entry, error) {
	return nil, nil
}
func (m *mapLocalBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	e, ok := m.files[ref.Path]
	if !ok {
		// Recovery joins local dst refs with filepath.Join (backslashes on
		// Windows); the fixture keys are slash-based so normalize both ways.
		e, ok = m.files[filepath.ToSlash(ref.Path)]
	}
	return e, ok, nil
}
func (m *mapLocalBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (m *mapLocalBackend) MoveRename(_ context.Context, _, _ storage.BackendRef, _ string) (adapter.OpResult, error) {
	return adapter.OpResult{}, nil
}
func (m *mapLocalBackend) DeleteEmptyDir(_ context.Context, _ storage.BackendRef) error { return nil }
func (m *mapLocalBackend) Purge(_ context.Context, _ storage.BackendRef) error          { return nil }
func (m *mapLocalBackend) ComputeSHA1(_ context.Context, _ storage.BackendRef) (string, error) {
	return "", nil
}

func TestRecoverInterruptedRunsPreExistingDst(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exec := New(store, nil, nil)

	run := storage.RunRecord{ID: "run-crash", PlanID: "plan-crash", Backend: "local", LibraryRoot: "/lib", Status: "running"}
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	// Seq 1: dst pre-existed and src STILL exists -> must NOT be marked applied.
	_ = store.AppendJournal(storage.JournalEntry{
		Run: "run-crash", Seq: 1, Phase: "intent", Op: "move", Backend: "local",
		Src:        storage.JournalRef{Ref: "/lib/in/a.mp4", Parent: "/lib/in", Name: "a.mp4"},
		Dst:        storage.JournalRef{Parent: "/lib/out", Name: "a.mp4"},
		Reversible: true,
	})
	// Seq 2: dst exists and src is gone -> genuinely applied.
	_ = store.AppendJournal(storage.JournalEntry{
		Run: "run-crash", Seq: 2, Phase: "intent", Op: "move", Backend: "local",
		Src:        storage.JournalRef{Ref: "/lib/in/b.mp4", Parent: "/lib/in", Name: "b.mp4"},
		Dst:        storage.JournalRef{Parent: "/lib/out", Name: "b.mp4"},
		Reversible: true,
	})

	be := &mapLocalBackend{files: map[string]adapter.Entry{
		"/lib/in/a.mp4":  {Name: "a.mp4", Kind: "file"},
		"/lib/out/a.mp4": {Name: "a.mp4", Kind: "file"},
		"/lib/out/b.mp4": {Name: "b.mp4", Kind: "file"},
	}}
	n, err := exec.RecoverInterruptedRuns(context.Background(), map[string]adapter.Backend{"local": be})
	if err != nil || n != 1 {
		t.Fatalf("RecoverInterruptedRuns = (%d, %v), want (1, nil)", n, err)
	}
	entries, err := store.ReadJournal("run-crash")
	if err != nil {
		t.Fatal(err)
	}
	bySeq := map[int]storage.JournalEntry{}
	for _, e := range storage.LatestJournalBySeq(entries) {
		bySeq[e.Seq] = e
	}
	if bySeq[1].Phase != "failed" || bySeq[1].Err == nil || !bySeq[1].Err.Uncertain {
		t.Fatalf("seq 1 with pre-existing dst and intact src must be failed/uncertain, got %+v", bySeq[1])
	}
	if bySeq[2].Phase != "applied" || bySeq[2].Actual == nil {
		t.Fatalf("seq 2 with dst present and src absent must be applied, got %+v", bySeq[2])
	}
}
