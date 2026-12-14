package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fake115PreflightBackend struct {
	dirs  map[string][]adapter.Entry
	errs  map[string]error
	delay time.Duration
}

func (f *fake115PreflightBackend) Kind() string { return "p115" }
func (f *fake115PreflightBackend) ListDir(ctx context.Context, ref storage.BackendRef) ([]adapter.Entry, error) {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err, ok := f.errs[ref.FID]; ok {
		return nil, err
	}
	return f.dirs[ref.FID], nil
}
func (f *fake115PreflightBackend) Stat(context.Context, storage.BackendRef) (adapter.Entry, bool, error) {
	return adapter.Entry{}, false, nil
}
func (f *fake115PreflightBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (f *fake115PreflightBackend) MoveRename(context.Context, storage.BackendRef, storage.BackendRef, string) (adapter.OpResult, error) {
	return adapter.OpResult{}, nil
}
func (f *fake115PreflightBackend) DeleteEmptyDir(context.Context, storage.BackendRef) error {
	return nil
}
func (f *fake115PreflightBackend) Purge(context.Context, storage.BackendRef) error { return nil }
func (f *fake115PreflightBackend) ComputeSHA1(context.Context, storage.BackendRef) (string, error) {
	return "", nil
}

func TestTargetPreflightBlocksExistingDestination(t *testing.T) {
	root := t.TempDir()
	destDir := filepath.Join(root, "library", "Movies")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "film.mp4"), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	be := adapter.NewLocalBackend([]string{root}, filepath.Join(root, ".sorter-data"))
	plan := storage.PlanRecord{
		Backend: "local",
		Operations: []storage.PlanOperation{{
			Seq: 2, OpType: "move", UnitID: "incoming", SrcRef: storage.BackendRef{Path: filepath.Join(root, "inbox", "film.mp4")},
			DstParentRef: storage.BackendRef{Path: destDir}, DstName: "film.mp4",
		}},
	}

	got := addExistingTargetConflicts(context.Background(), plan, be)
	if got.Stats.BlockingConflicts != 1 || len(got.Conflicts) != 1 || got.Conflicts[0].Code != "TARGET_EXISTS_FILE" {
		t.Fatalf("expected existing destination conflict, got stats=%+v conflicts=%+v", got.Stats, got.Conflicts)
	}
}

func TestTargetPreflightAllowsDestinationVacatedEarlier(t *testing.T) {
	root := t.TempDir()
	destDir := filepath.Join(root, "library")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	occupant := filepath.Join(destDir, "film.mp4")
	if err := os.WriteFile(occupant, []byte("moving away"), 0o600); err != nil {
		t.Fatal(err)
	}
	be := adapter.NewLocalBackend([]string{root}, filepath.Join(root, ".sorter-data"))
	plan := storage.PlanRecord{
		Backend: "local",
		Operations: []storage.PlanOperation{
			{Seq: 1, OpType: "move", UnitID: "occupant", SrcRef: storage.BackendRef{Path: occupant}, DstParentRef: storage.BackendRef{Path: root}, DstName: "moved.mp4"},
			{Seq: 2, OpType: "move", UnitID: "incoming", SrcRef: storage.BackendRef{Path: filepath.Join(root, "inbox", "film.mp4")}, DstParentRef: storage.BackendRef{Path: destDir}, DstName: "film.mp4"},
		},
	}

	got := addExistingTargetConflicts(context.Background(), plan, be)
	if got.Stats.BlockingConflicts != 0 || len(got.Conflicts) != 0 {
		t.Fatalf("destination vacated by an earlier operation should be allowed, got %+v", got.Conflicts)
	}
}

func TestTargetPreflightResolvesNestedP115Destination(t *testing.T) {
	be := &fake115PreflightBackend{dirs: map[string][]adapter.Entry{
		"root":   {{Name: "Movies", Kind: "dir", BackendRef: storage.BackendRef{FID: "movies"}}},
		"movies": {{Name: "2024", Kind: "dir", BackendRef: storage.BackendRef{FID: "year"}}},
		"year":   {{Name: "film.mp4", Kind: "file", BackendRef: storage.BackendRef{FID: "existing"}}},
	}}
	plan := storage.PlanRecord{
		Backend: "p115",
		Operations: []storage.PlanOperation{{
			Seq: 1, OpType: "move", UnitID: "incoming", SrcRef: storage.BackendRef{FID: "incoming"},
			DstParentRef: storage.BackendRef{ParentCID: "root", Path: "Movies/2024"}, DstName: "film.mp4",
		}},
	}

	got := addExistingTargetConflicts(context.Background(), plan, be)
	if got.Stats.BlockingConflicts != 1 || len(got.Conflicts) != 1 || got.Conflicts[0].Code != "TARGET_EXISTS_FILE" {
		t.Fatalf("expected nested p115 destination conflict, got stats=%+v conflicts=%+v", got.Stats, got.Conflicts)
	}
}

type fakeLocalFaultBackend struct {
	statErr map[string]error
	listErr map[string]error
	dirs    map[string][]adapter.Entry
}

func (f *fakeLocalFaultBackend) Kind() string { return "local" }
func (f *fakeLocalFaultBackend) Stat(_ context.Context, ref storage.BackendRef) (adapter.Entry, bool, error) {
	if err, ok := f.statErr[ref.Path]; ok {
		return adapter.Entry{}, false, err
	}
	if _, ok := f.dirs[ref.Path]; ok {
		return adapter.Entry{Name: filepath.Base(ref.Path), Kind: "dir", BackendRef: ref}, true, nil
	}
	return adapter.Entry{}, false, nil
}
func (f *fakeLocalFaultBackend) ListDir(_ context.Context, ref storage.BackendRef) ([]adapter.Entry, error) {
	if err, ok := f.listErr[ref.Path]; ok {
		return nil, err
	}
	return f.dirs[ref.Path], nil
}
func (f *fakeLocalFaultBackend) EnsureDir(_ context.Context, root storage.BackendRef, _ string) (storage.BackendRef, error) {
	return root, nil
}
func (f *fakeLocalFaultBackend) MoveRename(context.Context, storage.BackendRef, storage.BackendRef, string) (adapter.OpResult, error) {
	return adapter.OpResult{}, nil
}
func (f *fakeLocalFaultBackend) DeleteEmptyDir(context.Context, storage.BackendRef) error { return nil }
func (f *fakeLocalFaultBackend) Purge(context.Context, storage.BackendRef) error          { return nil }
func (f *fakeLocalFaultBackend) ComputeSHA1(context.Context, storage.BackendRef) (string, error) {
	return "", nil
}

func TestTargetPreflightIsolatesPermissionDeniedAndUnavailableDirs(t *testing.T) {
	be := &fakeLocalFaultBackend{
		listErr: map[string]error{
			"/lib/restricted": fmt.Errorf("read dir: %w", fs.ErrPermission),
			"/lib/offline":    errors.New("temporary network mount disconnect"),
		},
		dirs: map[string][]adapter.Entry{
			"/lib/restricted": nil,
			"/lib/offline":    nil,
			"/lib/movies": {
				{Name: "dup.mp4", Kind: "file", BackendRef: storage.BackendRef{Path: "/lib/movies/dup.mp4"}},
			},
		},
	}
	plan := storage.PlanRecord{
		Backend: "local",
		Operations: []storage.PlanOperation{
			{Seq: 1, OpType: "move", UnitID: "u1", SrcRef: storage.BackendRef{Path: "/in/a.mp4"}, DstParentRef: storage.BackendRef{Path: "/lib/restricted"}, DstName: "a.mp4"},
			{Seq: 2, OpType: "move", UnitID: "u2", SrcRef: storage.BackendRef{Path: "/in/b.mp4"}, DstParentRef: storage.BackendRef{Path: "/lib/offline"}, DstName: "b.mp4"},
			{Seq: 3, OpType: "move", UnitID: "u3", SrcRef: storage.BackendRef{Path: "/in/dup.mp4"}, DstParentRef: storage.BackendRef{Path: "/lib/movies"}, DstName: "dup.mp4"},
		},
	}

	got, metrics := addExistingTargetConflictsWithMetrics(context.Background(), plan, be)
	if got.Stats.WarningCount != 1 {
		t.Fatalf("expected 1 warning, got %+v", got.Stats)
	}
	if got.Stats.BlockingConflicts != 1 {
		t.Fatalf("readable directory conflict should still be detected after isolating unreadable dirs, got stats=%+v conflicts=%+v", got.Stats, got.Conflicts)
	}
	if metrics.CheckedOps != 1 || metrics.SkippedOps != 2 || metrics.Conflicts != 1 {
		t.Fatalf("unexpected preflight metrics: %+v", metrics)
	}
	if metrics.SkipReasons["permission_denied"] != 1 || metrics.SkipReasons["dir_unavailable"] != 1 {
		t.Fatalf("unexpected skip reasons: %+v", metrics.SkipReasons)
	}
}

func TestTargetPreflightTimeoutStopsRemainingAndRecordsSkipReason(t *testing.T) {
	be := &fake115PreflightBackend{
		delay: 40 * time.Millisecond,
		dirs: map[string][]adapter.Entry{
			"root": {{Name: "Movies", Kind: "dir", BackendRef: storage.BackendRef{FID: "m"}}},
			"m":    {},
		},
	}
	plan := storage.PlanRecord{
		Backend: "p115",
		Operations: []storage.PlanOperation{
			{Seq: 1, OpType: "move", UnitID: "u1", SrcRef: storage.BackendRef{FID: "s1"}, DstParentRef: storage.BackendRef{ParentCID: "root", Path: "Movies"}, DstName: "a.mp4"},
			{Seq: 2, OpType: "move", UnitID: "u2", SrcRef: storage.BackendRef{FID: "s2"}, DstParentRef: storage.BackendRef{ParentCID: "root", Path: "Movies"}, DstName: "b.mp4"},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()

	got, metrics := addExistingTargetConflictsWithMetrics(ctx, plan, be)
	if got.Stats.WarningCount != 1 {
		t.Fatalf("expected warning on preflight timeout, got %+v", got.Stats)
	}
	if metrics.SkipReasons["timeout"] != 2 || metrics.SkippedOps != 2 {
		t.Fatalf("expected timeout skip count 2, got %+v", metrics)
	}
}

func BenchmarkTargetPreflightLargeLocalDir(b *testing.B) {
	root := b.TempDir()
	destDir := filepath.Join(root, "library", "Movies")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := range 500 {
		p := filepath.Join(destDir, fmt.Sprintf("existing-%04d.mp4", i))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	be := adapter.NewLocalBackend([]string{root}, filepath.Join(root, ".sorter-data"))
	ops := make([]storage.PlanOperation, 200)
	for i := range ops {
		ops[i] = storage.PlanOperation{
			Seq:          i + 1,
			OpType:       "move",
			UnitID:       fmt.Sprintf("u-%d", i),
			SrcRef:       storage.BackendRef{Path: filepath.Join(root, "inbox", fmt.Sprintf("in-%04d.mp4", i))},
			DstParentRef: storage.BackendRef{Path: destDir},
			DstName:      fmt.Sprintf("incoming-%04d.mp4", i),
		}
	}
	plan := storage.PlanRecord{Backend: "local", Operations: ops}
	b.ResetTimer()
	for range b.N {
		_, _ = addExistingTargetConflictsWithMetrics(context.Background(), plan, be)
	}
}

func BenchmarkTargetPreflightDeepP115Dirs(b *testing.B) {
	dirs := map[string][]adapter.Entry{
		"root": {{Name: "L1", Kind: "dir", BackendRef: storage.BackendRef{FID: "d1"}}},
		"d1":   {{Name: "L2", Kind: "dir", BackendRef: storage.BackendRef{FID: "d2"}}},
		"d2":   {{Name: "L3", Kind: "dir", BackendRef: storage.BackendRef{FID: "d3"}}},
		"d3":   {{Name: "L4", Kind: "dir", BackendRef: storage.BackendRef{FID: "d4"}}},
		"d4":   {{Name: "L5", Kind: "dir", BackendRef: storage.BackendRef{FID: "d5"}}},
		"d5":   {{Name: "L6", Kind: "dir", BackendRef: storage.BackendRef{FID: "d6"}}},
	}
	leaf := make([]adapter.Entry, 200)
	for i := range leaf {
		leaf[i] = adapter.Entry{Name: fmt.Sprintf("file-%04d.mkv", i), Kind: "file", BackendRef: storage.BackendRef{FID: fmt.Sprintf("f-%d", i)}}
	}
	dirs["d6"] = leaf
	be := &fake115PreflightBackend{dirs: dirs}
	ops := make([]storage.PlanOperation, 100)
	for i := range ops {
		ops[i] = storage.PlanOperation{
			Seq:          i + 1,
			OpType:       "move",
			UnitID:       fmt.Sprintf("u-%d", i),
			SrcRef:       storage.BackendRef{FID: fmt.Sprintf("src-%d", i)},
			DstParentRef: storage.BackendRef{ParentCID: "root", Path: "L1/L2/L3/L4/L5/L6"},
			DstName:      fmt.Sprintf("new-%04d.mkv", i),
		}
	}
	plan := storage.PlanRecord{Backend: "p115", Operations: ops}
	b.ResetTimer()
	for range b.N {
		_, _ = addExistingTargetConflictsWithMetrics(context.Background(), plan, be)
	}
}
