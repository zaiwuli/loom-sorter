package planner

import (
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestCrossRootMoveSameRelDirNotDropped(t *testing.T) {
	rs, err := rules.ParseYAML(`
version: 1
defaults:
  conflict: skip
rules:
  - id: move-movies
    tier: explicit
    priority: 100
    match:
      all:
        - name_contains_any: ["movie"]
    action:
      type: move
      target: "Movies"
`)
	if err != nil {
		t.Fatalf("parse rules: %v", err)
	}
	item := storage.SnapshotItem{
		ItemID:     "it-1",
		RelPath:    "Movies/movie.mp4",
		Name:       "movie.mp4",
		Kind:       "file",
		BackendRef: storage.BackendRef{Path: "/staging/Movies/movie.mp4"},
	}
	analysis := analyzer.AnalysisResult{
		Units: []rules.UnitFacts{{
			UnitID:  item.ItemID,
			RelPath: item.RelPath,
			Name:    item.Name,
			Kind:    "file",
		}},
		ItemsByID: map[string]storage.SnapshotItem{item.ItemID: item},
	}

	// Cross-root: Snapshot.RootRef != LibraryRoot -> must emit move op, not drop as noop.
	crossRes := BuildPlan(BuildInput{
		LibraryRoot: "/library",
		Snapshot:    storage.Snapshot{ID: "snap1", Backend: "local", RootRef: "/staging"},
		RuleSet:     rs,
		Analysis:    analysis,
	})
	moveCount := 0
	for _, op := range crossRes.Plan.Operations {
		if op.OpType == "move" && op.DstName == "movie.mp4" {
			moveCount++
		}
	}
	if moveCount != 1 {
		t.Fatalf("expected 1 cross-root move op, got %d (ops=%+v)", moveCount, crossRes.Plan.Operations)
	}

	// Same-root: Snapshot.RootRef == LibraryRoot -> still dropped as noop.
	sameRes := BuildPlan(BuildInput{
		LibraryRoot: "/library",
		Snapshot:    storage.Snapshot{ID: "snap2", Backend: "local", RootRef: "/library"},
		RuleSet:     rs,
		Analysis:    analysis,
	})
	if len(sameRes.Plan.Operations) != 0 {
		t.Fatalf("expected 0 ops for same-root noop, got %+v", sameRes.Plan.Operations)
	}
}

func TestEmptyDirectoryCleanupSettingControlsPlannedRemoval(t *testing.T) {
	rs, err := rules.ParseYAML(rules.DefaultRuleSetYAML())
	if err != nil {
		t.Fatalf("parse default rules: %v", err)
	}
	item := storage.SnapshotItem{
		ItemID:     "empty-dir",
		Name:       "empty",
		RelPath:    "empty",
		Kind:       "dir",
		BackendRef: storage.BackendRef{Path: "/library/empty", ParentCID: "/library"},
	}
	in := BuildInput{
		LibraryRoot: "/library",
		Snapshot:    storage.Snapshot{ID: "snap-empty", Backend: "local", RootRef: "/library"},
		RuleSet:     rs,
		Analysis: analyzer.AnalysisResult{
			Units:     []rules.UnitFacts{{UnitID: item.ItemID, Name: item.Name, RelPath: item.RelPath, Kind: "dir", EmptyDir: true}},
			ItemsByID: map[string]storage.SnapshotItem{item.ItemID: item},
		},
	}

	rs.Defaults.AutoCleanEmptyDirs = false
	if got := BuildPlan(in).Plan.Stats.RmdirEmptyCount; got != 0 {
		t.Fatalf("cleanup disabled but planned %d empty-dir removals", got)
	}

	rs.Defaults.AutoCleanEmptyDirs = true
	if got := BuildPlan(in).Plan.Stats.RmdirEmptyCount; got != 1 {
		t.Fatalf("cleanup enabled planned %d empty-dir removals, want 1", got)
	}
}
