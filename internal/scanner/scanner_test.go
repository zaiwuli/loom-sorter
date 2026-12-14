package scanner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fakeScanBackend struct {
	dirs       map[string][]adapter.Entry
	listErrs   map[string]error
	blockHash  bool
	hashCalls  int
	cancelHash bool
	cancel     context.CancelFunc
}

func (f *fakeScanBackend) Kind() string { return "local" }
func (f *fakeScanBackend) ListDir(_ context.Context, ref storage.BackendRef) ([]adapter.Entry, error) {
	if err, ok := f.listErrs[ref.Path]; ok {
		return nil, err
	}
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
func (f *fakeScanBackend) ComputeSHA1(ctx context.Context, _ storage.BackendRef) (string, error) {
	f.hashCalls++
	if f.cancelHash && f.cancel != nil {
		f.cancel()
		return "", ctx.Err()
	}
	if f.blockHash {
		<-ctx.Done()
		return "", ctx.Err()
	}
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

func TestScanTimeBudgetAppliesDuringFileHashing(t *testing.T) {
	be := &fakeScanBackend{
		blockHash: true,
		dirs: map[string][]adapter.Entry{
			"r": {fileEntry("r", "large-a.mkv"), fileEntry("r", "large-b.mkv")},
		},
	}
	job, snap, err := (&Scanner{}).ScanInMemory(context.Background(), be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 1, MaxDirs: 10, MaxItems: 10, ComputeLocalSHA: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !job.Truncated || job.TruncateReason != "TIME_BUDGET_REACHED" {
		t.Fatalf("expected time-budget truncation, got truncated=%v reason=%q", job.Truncated, job.TruncateReason)
	}
	if len(snap.Items) != 1 || len(job.Cursor.Queue) == 0 || job.Cursor.Queue[0].Offset != 1 {
		t.Fatalf("expected one hashed-timeout item and resumable offset 1, got items=%d queue=%+v", len(snap.Items), job.Cursor.Queue)
	}
}

func TestScanHashByteBudgetResumesWithoutLosingItems(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sc := &Scanner{Store: store}
	large := int64(256 * 1024 * 1024)
	entries := make([]adapter.Entry, 5)
	for i := range entries {
		entries[i] = fileEntry("r", fmt.Sprintf("f%d.mkv", i+1))
		entries[i].Size = large
	}
	be := &fakeScanBackend{dirs: map[string][]adapter.Entry{"r": entries}}
	ctx := context.Background()
	job, snap, err := sc.RunScan(ctx, be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10, ComputeLocalSHA: true,
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !job.Truncated || job.TruncateReason != "HASH_BUDGET_REACHED" || len(snap.Items) != 4 || job.Cursor.Queue[0].Offset != 4 {
		t.Fatalf("first pass did not stop at the hash budget: truncated=%v reason=%q items=%d queue=%+v", job.Truncated, job.TruncateReason, len(snap.Items), job.Cursor.Queue)
	}
	job, snap, err = sc.RunScan(ctx, be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10, ComputeLocalSHA: true,
	}, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete || len(snap.Items) != 5 || be.hashCalls != 5 {
		t.Fatalf("resumed scan lost work: complete=%v items=%d hash_calls=%d", snap.Complete, len(snap.Items), be.hashCalls)
	}
}

func TestCanceledHashPassResumesFromPersistedCursor(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sc := &Scanner{Store: store}
	ctx, cancel := context.WithCancel(context.Background())
	be := &fakeScanBackend{
		cancelHash: true,
		cancel:     cancel,
		dirs: map[string][]adapter.Entry{
			"r": {fileEntry("r", "first.mkv"), fileEntry("r", "second.mkv")},
		},
	}
	job, _, err := sc.RunScan(ctx, be, nil, StartOptions{RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10, ComputeLocalSHA: true}, "")
	if err == nil || len(job.Cursor.Queue) == 0 || job.Cursor.Queue[0].Offset != 0 {
		t.Fatalf("canceled pass did not preserve its uncommitted cursor: err=%v queue=%+v", err, job.Cursor.Queue)
	}

	be.cancelHash = false
	job, snap, err := sc.RunScan(context.Background(), be, nil, StartOptions{RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10, ComputeLocalSHA: true}, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete || len(snap.Items) != 2 {
		t.Fatalf("resumed pass lost canceled-pass items: complete=%v items=%+v job=%+v", snap.Complete, snap.Items, job)
	}
}

func TestScanMetricsAndCachedSHA1SkipsHashBudget(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	payload := make([]byte, 1024)
	for i := range 3 {
		payload[0] = byte(i + 1)
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("clip-%d.bin", i)), payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storage.Open(dataDir, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	be := adapter.NewLocalBackend([]string{root}, dataDir)
	sc := &Scanner{Store: store}
	opts := StartOptions{
		RootRef:           root,
		TimeBudgetSec:     30,
		MaxDirs:           10,
		MaxItems:          20,
		MaxLocalHashBytes: 2048, // Fits 2 files (2 KiB) per pass
		ComputeLocalSHA:   true,
	}

	job, snap, err := sc.RunScan(context.Background(), be, nil, opts, "")
	if err != nil {
		t.Fatal(err)
	}
	if !job.Truncated || job.TruncateReason != "HASH_BUDGET_REACHED" || len(snap.Items) != 2 {
		t.Fatalf("pass 1 expected HASH_BUDGET_REACHED after 2 items, got truncated=%v reason=%q items=%d", job.Truncated, job.TruncateReason, len(snap.Items))
	}
	job, snap, err = sc.RunScan(context.Background(), be, nil, opts, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete || len(snap.Items) != 3 {
		t.Fatalf("pass 2 expected complete scan with 3 items, got complete=%v items=%d", snap.Complete, len(snap.Items))
	}

	// Second full scan hits the warm local SHA1 cache for all 3 files and should
	// complete in a single pass without triggering HASH_BUDGET_REACHED.
	job2, snap2, err := sc.RunScan(context.Background(), be, nil, opts, "")
	if err != nil {
		t.Fatal(err)
	}
	if !snap2.Complete || job2.Truncated || len(snap2.Items) != 3 {
		t.Fatalf("warm-cache scan should finish in 1 pass, got complete=%v truncated=%v items=%d", snap2.Complete, job2.Truncated, len(snap2.Items))
	}
	stats := sc.Stats()
	if stats.BudgetHits["HASH_BUDGET_REACHED"] != 1 {
		t.Fatalf("expected exactly 1 HASH_BUDGET_REACHED trigger, got %+v", stats.BudgetHits)
	}
	if stats.LastPass.HashCacheHits != 3 || stats.LastPass.HashedFiles != 0 {
		t.Fatalf("expected 3 cache hits and 0 disk hashes on warm pass, got %+v", stats.LastPass)
	}
}

func TestScanTransientListDirFailurePreservesCursorForResume(t *testing.T) {
	store, err := storage.Open(t.TempDir(), "test-key")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sc := &Scanner{Store: store}

	be := &fakeScanBackend{
		dirs: map[string][]adapter.Entry{
			"r": {
				fileEntry("r", "top.mkv"),
				{StableKey: "local:r/sub", BackendRef: storage.BackendRef{Path: "sub"}, Name: "sub", Kind: "dir"},
			},
			"sub": {
				fileEntry("sub", "nested.mkv"),
			},
		},
		listErrs: map[string]error{
			"sub": fmt.Errorf("open sub: %w", fs.ErrPermission),
		},
	}

	job, _, err := sc.RunScan(context.Background(), be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10,
	}, "")
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("expected permission error, got %v", err)
	}
	if job.Status != "failed" || len(job.Cursor.Queue) != 1 || job.Cursor.Queue[0].Ref != "r" {
		t.Fatalf("failed pass did not restore pass-start cursor: status=%q queue=%+v", job.Status, job.Cursor.Queue)
	}

	delete(be.listErrs, "sub")
	job, snap, err := sc.RunScan(context.Background(), be, nil, StartOptions{
		RootRef: "r", TimeBudgetSec: 30, MaxDirs: 10, MaxItems: 10,
	}, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete || len(snap.Items) != 3 {
		t.Fatalf("resumed scan after transient dir error lost items: complete=%v items=%d", snap.Complete, len(snap.Items))
	}
}

func BenchmarkScannerLargeDir(b *testing.B) {
	entries := make([]adapter.Entry, 1000)
	for i := range entries {
		entries[i] = fileEntry("r", fmt.Sprintf("video-%04d.mkv", i))
	}
	be := &fakeScanBackend{dirs: map[string][]adapter.Entry{"r": entries}}
	sc := &Scanner{}
	opts := StartOptions{RootRef: "r", TimeBudgetSec: 30, MaxDirs: 100, MaxItems: 2000}
	b.ResetTimer()
	for range b.N {
		if _, _, err := sc.ScanInMemory(context.Background(), be, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkScannerDeepDirs(b *testing.B) {
	dirs := make(map[string][]adapter.Entry)
	cur := "r"
	for depth := range 8 {
		next := fmt.Sprintf("d-%d", depth)
		entries := make([]adapter.Entry, 0, 21)
		for i := range 20 {
			entries = append(entries, fileEntry(cur, fmt.Sprintf("f-%d-%d.mp4", depth, i)))
		}
		if depth < 7 {
			entries = append(entries, adapter.Entry{
				StableKey:  "local:" + next,
				BackendRef: storage.BackendRef{Path: next},
				Name:       next,
				Kind:       "dir",
			})
		}
		dirs[cur] = entries
		cur = next
	}
	be := &fakeScanBackend{dirs: dirs}
	sc := &Scanner{}
	opts := StartOptions{RootRef: "r", TimeBudgetSec: 30, MaxDirs: 100, MaxItems: 2000}
	b.ResetTimer()
	for range b.N {
		if _, _, err := sc.ScanInMemory(context.Background(), be, nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}
