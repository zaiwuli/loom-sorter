package rollback

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fakeRollbackBackend struct {
	found     bool
	kind      string
	paths     map[string]adapter.Entry
	statByFID map[string]adapter.Entry
}

func (f *fakeRollbackBackend) Kind() string {
	if f.kind != "" {
		return f.kind
	}
	return "p115"
}
func (f *fakeRollbackBackend) ListDir(_ context.Context, _ storage.BackendRef) ([]adapter.Entry, error) {
	return nil, nil
}
func (f *fakeRollbackBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	if ref.Path != "" && f.paths != nil {
		if e, ok := f.paths[ref.Path]; ok {
			return e, true, nil
		}
		return adapter.Entry{}, false, nil
	}
	if f.statByFID != nil {
		if e, ok := f.statByFID[ref.FID]; ok {
			return e, true, nil
		}
		return adapter.Entry{}, false, nil
	}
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

func setupUncertainRunCustom(t *testing.T, store *storage.Store, runID, backend string, ent storage.JournalEntry) {
	t.Helper()
	run := storage.RunRecord{ID: runID, PlanID: "plan1", Backend: backend, LibraryRoot: "0", Status: "partial"}
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	ent.Run = runID
	ent.Backend = backend
	intent := ent
	intent.Phase = "intent"
	intent.Err = nil
	if err := store.AppendJournal(intent); err != nil {
		t.Fatal(err)
	}
	failed := ent
	failed.Phase = "failed"
	failed.Actual = nil
	failed.Err = &storage.JournalErr{Code: "LOOM_LINK_TIMEOUT", Message: "timeout", Uncertain: true}
	if err := store.AppendJournal(failed); err != nil {
		t.Fatal(err)
	}
}

// Partial move+rename (moved under old name) for local and cd2 must still
// produce an inverse op; cd2 paths must use forward slashes.
func TestRollbackUncertainPartialMoveLocalAndCD2(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend string
		dstDir  string
	}{
		{"local", "local", "/media/dst"},
		{"cd2", "cd2", "/115open/dst"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := storage.Open(t.TempDir(), "test-key")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			ent := storage.JournalEntry{
				Seq: 1, Op: "move_rename", Reversible: true,
				Src: storage.JournalRef{Ref: "/media/src/old.zip", Parent: "/media/src", Name: "old.zip"},
				Dst: storage.JournalRef{Parent: tc.dstDir, Name: "new.zip"},
			}
			if tc.backend == "cd2" {
				ent.Src = storage.JournalRef{Ref: "/115open/src/old.zip", Parent: "/115open/src", Name: "old.zip"}
			}
			setupUncertainRunCustom(t, store, "run1", tc.backend, ent)
			oldPath := tc.dstDir + "/old.zip"
			if tc.backend == "local" {
				oldPath = filepath.Join(tc.dstDir, "old.zip")
			}
			fake := &fakeRollbackBackend{
				kind: tc.backend,
				paths: map[string]adapter.Entry{
					oldPath: {StableKey: "k", BackendRef: storage.BackendRef{Path: oldPath, ParentCID: tc.dstDir}, Name: "old.zip", Kind: "file"},
				},
			}
			plan, err := BuildRollbackPlan(context.Background(), store, fake, "run1", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Operations) != 1 {
				t.Fatalf("expected inverse op for partial move, got %d conflicts=%+v", len(plan.Operations), plan.Conflicts)
			}
			op := plan.Operations[0]
			if op.SrcRef.Path != oldPath {
				t.Fatalf("expected probe path %q (forward slashes), got %q", oldPath, op.SrcRef.Path)
			}
			if op.DstName != "old.zip" {
				t.Fatalf("inverse op should restore old name, got %q", op.DstName)
			}
		})
	}
}

// p115 entries whose Dst.Parent is not a valid CID must not probe at all.
func TestRollbackUncertainP115NonCIDParent(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ent := storage.JournalEntry{
		Seq: 1, Op: "move", Reversible: true,
		Src: storage.JournalRef{Ref: "fid:f1", Parent: "fid:100", Name: "a.zip"},
		Dst: storage.JournalRef{Parent: "fid:relative/path", Name: "a.zip"},
	}
	setupUncertainRunCustom(t, store, "run1", "p115", ent)
	plan, err := BuildRollbackPlan(context.Background(), store, &fakeRollbackBackend{found: true}, "run1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Operations) != 0 {
		t.Fatalf("non-CID parent must not produce an op, got %+v", plan.Operations)
	}
	found := false
	for _, c := range plan.Conflicts {
		if c.Code == "UNCERTAIN_UNRESOLVED" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected UNCERTAIN_UNRESOLVED conflict, got %+v", plan.Conflicts)
	}
}

// In-place rename that never took effect (old name still present) must not
// be misjudged as applied.
func TestRollbackInPlaceRenameNotApplied(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ent := storage.JournalEntry{
		Seq: 1, Op: "rename", Reversible: true,
		Src: storage.JournalRef{Ref: "fid:f1", Parent: "fid:100", Name: "old.zip"},
		Dst: storage.JournalRef{Parent: "fid:100", Name: "new.zip"},
	}
	setupUncertainRunCustom(t, store, "run1", "p115", ent)
	fake := &fakeRollbackBackend{statByFID: map[string]adapter.Entry{
		"f1": {StableKey: "p115:f1", BackendRef: storage.BackendRef{FID: "f1", ParentCID: "100"}, Name: "old.zip", Kind: "file"},
	}}
	plan, err := BuildRollbackPlan(context.Background(), store, fake, "run1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Operations) != 0 {
		t.Fatalf("rename that never applied must not produce an op, got %+v", plan.Operations)
	}
}

func TestRollbackUncertainP115CIDPrefix(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ent := storage.JournalEntry{
		Seq: 1, Op: "move_rename", Reversible: true,
		Src: storage.JournalRef{Ref: "fid:f1", Parent: "fid:100", Name: "old.zip"},
		Dst: storage.JournalRef{Parent: "cid:200", Name: "new.zip"},
	}
	setupUncertainRunCustom(t, store, "run-cid", "p115", ent)
	fake := &fakeRollbackBackend{statByFID: map[string]adapter.Entry{
		"f1": {StableKey: "p115:f1", BackendRef: storage.BackendRef{FID: "f1", ParentCID: "200"}, Name: "old.zip", Kind: "file"},
	}}
	plan, err := BuildRollbackPlan(context.Background(), store, fake, "run-cid", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Operations) != 1 || plan.Operations[0].SrcRef.ParentCID != "200" {
		t.Fatalf("expected 1 rollback op with ParentCID=200, got ops=%+v conflicts=%+v", plan.Operations, plan.Conflicts)
	}
}
