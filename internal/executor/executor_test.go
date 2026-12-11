package executor

import (
	"context"
	"errors"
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
