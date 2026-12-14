package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

type fake115PreflightBackend struct {
	dirs map[string][]adapter.Entry
}

func (f *fake115PreflightBackend) Kind() string { return "p115" }
func (f *fake115PreflightBackend) ListDir(_ context.Context, ref storage.BackendRef) ([]adapter.Entry, error) {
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
