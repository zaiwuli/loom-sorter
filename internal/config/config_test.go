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

func TestBudgetEnvOverridesAndDefaults(t *testing.T) {
	t.Setenv("SORTER_PREFLIGHT_TIMEOUT_MS", "2500")
	t.Setenv("SORTER_MAX_HASH_BYTES_PER_PASS", "536870912")
	t.Setenv("SORTER_SHA1_CACHE_MAX_ENTRIES", "2048")

	cfg := Load()
	if got := cfg.EffectivePreflightTimeout().Milliseconds(); got != 2500 {
		t.Fatalf("preflight timeout = %dms, want 2500ms", got)
	}
	if got := cfg.EffectiveMaxHashBytesPerPass(); got != 536870912 {
		t.Fatalf("max hash bytes = %d, want 536870912", got)
	}
	if got := cfg.EffectiveSHA1CacheMaxEntries(); got != 2048 {
		t.Fatalf("sha1 cache max = %d, want 2048", got)
	}

	var zero Config
	if got := zero.EffectivePreflightTimeout().Milliseconds(); got != DefaultPreflightTimeoutMs {
		t.Fatalf("zero config timeout = %dms, want %dms", got, DefaultPreflightTimeoutMs)
	}
	if got := zero.EffectiveMaxHashBytesPerPass(); got != DefaultMaxHashBytesPerPass {
		t.Fatalf("zero config hash bytes = %d, want %d", got, DefaultMaxHashBytesPerPass)
	}
	if got := zero.EffectiveSHA1CacheMaxEntries(); got != DefaultSHA1CacheMaxEntries {
		t.Fatalf("zero config cache max = %d, want %d", got, DefaultSHA1CacheMaxEntries)
	}
}
