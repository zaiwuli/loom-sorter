package scanner

import (
	"context"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fakeScanBackend struct {
	dirs map[string][]adapter.Entry
}

func (f *fakeScanBackend) Kind() string { return "local" }
func (f *fakeScanBackend) ListDir(_ context.Context, ref storage.BackendRef) ([]adapter.Entry, error) {
	if entries, ok := f.dirs[ref.Path]; ok {
		return entries, nil
	}
	return nil, nil
}
func (f *fakeScanBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	return adapter.Entry{}, false, nil
}
func (f *fakeScanBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (f *fakeScanBackend) MoveRename(_ context.Context, _, _ storage.BackendRef, _ string) (adapter.OpResult, error) {
	return adapter.OpResult{}, nil
}
func (f *fakeScanBackend) DeleteEmptyDir(_ context.Context, _ storage.BackendRef) error { return nil }
func (f *fakeScanBackend) Purge(_ context.Context, _ storage.BackendRef) error          { return nil }
func (f *fakeScanBackend) ComputeSHA1(_ context.Context, _ storage.BackendRef) (string, error) {
	return "", nil
}

func fileEntry(dirPath, name string) adapter.Entry {
	return adapter.Entry{
		StableKey:  "local:" + dirPath + "/" + name,
		BackendRef: storage.BackendRef{Path: dirPath + "/" + name},
		Name:       name,
		Kind:       "file",
		Size:       10,
	}
}

// TestScanResumeAfterMidDirectoryItemCap pins the fix for tail loss on item-cap
// truncation: a directory whose listing is cut by MaxItems must be revisited
// on resume with an entry offset, and the final snapshot must be complete
// with no duplicated or missing entries.
func TestScanResumeAfterMidDirectoryItemCap(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sc := &Scanner{Store: store}

	be := &fakeScanBackend{dirs: map[string][]adapter.Entry{
		"r": {
			fileEntry("r", "f1"),
			fileEntry("r", "f2"),
			fileEntry("r", "f3"),
			fileEntry("r", "f4"),
			{StableKey: "local:r/sub", BackendRef: storage.BackendRef{Path: "sub"}, Name: "sub", Kind: "dir"},
		},
		"sub": {
			fileEntry("sub", "f5"),
			fileEntry("sub", "f6"),
		},
	}}

	ctx := context.Background()
	job, snap, err := sc.RunScan(ctx, be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 100, MaxItems: 3,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !job.Truncated || snap.Complete || len(snap.Items) != 3 {
		t.Fatalf("pass1 expected truncated with 3 items, got truncated=%v complete=%v items=%d", job.Truncated, snap.Complete, len(snap.Items))
	}

	job, snap, err = sc.RunScan(ctx, be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 100, MaxItems: 100,
	}, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete {
		t.Fatalf("resumed scan must be complete, truncated=%v reason=%s", job.Truncated, job.TruncateReason)
	}
	names := map[string]int{}
	for _, it := range snap.Items {
		names[it.Name]++
	}
	for _, want := range []string{"f1", "f2", "f3", "f4", "f5", "f6", "sub"} {
		if names[want] != 1 {
			t.Fatalf("expected exactly one %q in resumed snapshot, counts=%v items=%d", want, names, len(snap.Items))
		}
	}
	if len(snap.Items) != 7 {
		t.Fatalf("expected 7 items total, got %d (%v)", len(snap.Items), names)
	}
}
