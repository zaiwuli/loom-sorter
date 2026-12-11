package rollback

import (
	"context"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fakeRollbackBackend struct {
	found bool
}

func (f *fakeRollbackBackend) Kind() string { return "p115" }
func (f *fakeRollbackBackend) ListDir(_ context.Context, _ storage.BackendRef) ([]adapter.Entry, error) {
	return nil, nil
}
func (f *fakeRollbackBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	if f.found && ref.FID == "f1" && ref.ParentCID == "200" {
		return adapter.Entry{
			StableKey:  "p115:f1",
			BackendRef: storage.BackendRef{FID: "f1", ParentCID: "200"},
			Name:       "a.zip",
			Kind:       "file",
		}, true, nil
	}
	return adapter.Entry{}, false, nil
}
func (f *fakeRollbackBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (f *fakeRollbackBackend) MoveRename(_ context.Context, _, _ storage.BackendRef, _ string) (adapter.OpResult, error) {
	return adapter.OpResult{}, nil
}
func (f *fakeRollbackBackend) DeleteEmptyDir(_ context.Context, _ storage.BackendRef) error {
	return nil
}
func (f *fakeRollbackBackend) Purge(_ context.Context, _ storage.BackendRef) error { return nil }
func (f *fakeRollbackBackend) ComputeSHA1(_ context.Context, _ storage.BackendRef) (string, error) {
	return "", nil
}

func setupUncertainRun(t *testing.T, store *storage.Store) {
	t.Helper()
	run := storage.RunRecord{
		ID: "run1", PlanID: "plan1", Backend: "p115", LibraryRoot: "0",
		Status: "partial",
	}
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	intent := storage.JournalEntry{
		Run: "run1", Seq: 1, Phase: "intent", Op: "move", Backend: "p115",
		Src:        storage.JournalRef{Ref: "fid:f1", Parent: "fid:100", Name: "a.zip"},
		Dst:        storage.JournalRef{Parent: "fid:200", Name: "a.zip"},
		Reversible: true,
	}
	if err := store.AppendJournal(intent); err != nil {
		t.Fatal(err)
	}
	failed := intent
	failed.Phase = "failed"
	failed.Err = &storage.JournalErr{Code: "LOOM_LINK_TIMEOUT", Message: "timeout", Uncertain: true}
	if err := store.AppendJournal(failed); err != nil {
		t.Fatal(err)
	}
}

// TestRollbackUncertainFailedProbe verifies that a failed-but-uncertain move
// whose destination is confirmed present via Stat produces an inverse op,
// and one that cannot be confirmed produces an explicit unresolved conflict
// instead of a silent skip (the entry has no journaled Actual).
func TestRollbackUncertainFailedProbe(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	setupUncertainRun(t, store)

	// Destination confirmed -> inverse op generated.
	plan, err := BuildRollbackPlan(context.Background(), store, &fakeRollbackBackend{found: true}, "run1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Operations) != 1 {
		t.Fatalf("expected 1 rollback op for confirmed uncertain move, got %d (conflicts=%+v)", len(plan.Operations), plan.Conflicts)
	}
	op := plan.Operations[0]
	if op.OpType != "move_rename" || op.SrcRef.FID != "f1" || op.DstParentRef.FID != "100" || op.DstName != "a.zip" {
		t.Fatalf("unexpected inverse op: %+v", op)
	}

	// Destination not confirmed -> no op, explicit UNCERTAIN_UNRESOLVED conflict.
	plan2, err := BuildRollbackPlan(context.Background(), store, &fakeRollbackBackend{found: false}, "run1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan2.Operations) != 0 {
		t.Fatalf("expected 0 rollback ops when probe misses, got %+v", plan2.Operations)
	}
	found := false
	for _, c := range plan2.Conflicts {
		if c.Code == "UNCERTAIN_UNRESOLVED" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected UNCERTAIN_UNRESOLVED conflict, got %+v", plan2.Conflicts)
	}
}
