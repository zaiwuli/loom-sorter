package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveHandoffDir(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	mediaRoot := filepath.Join(tmp, "media")
	loomDataDir := filepath.Join(tmp, "loomdata")
	baseDataDir := filepath.Join(tmp, "data")

	// Cold start (no candidate dirs exist): falls back to <baseDataDir>/handoff.
	if got := resolveHandoffDir(workDir, mediaRoot, loomDataDir, baseDataDir); got != filepath.Join(baseDataDir, "handoff") {
		t.Fatalf("cold-start fallback = %q, want %q", got, filepath.Join(baseDataDir, "handoff"))
	}

	// Same-host <mediaRoot>/.loom-work/.loom-handoff is discovered when /work is unmounted.
	mediaHandoff := filepath.Join(mediaRoot, ".loom-work", ".loom-handoff")
	if err := os.MkdirAll(mediaHandoff, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveHandoffDir(workDir, mediaRoot, loomDataDir, baseDataDir); got != mediaHandoff {
		t.Fatalf("mediaRoot handoff = %q, want %q", got, mediaHandoff)
	}
}
