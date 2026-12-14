package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestLocalComputeSHA1HonorsContextAndBoundsCache(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	filePath := filepath.Join(root, "sample.bin")
	if err := os.WriteFile(filePath, []byte("sample content"), 0o600); err != nil {
		t.Fatal(err)
	}
	be := NewLocalBackend([]string{root}, dataDir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := be.ComputeSHA1(ctx, storage.BackendRef{Path: filePath}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled hash error = %v, want context canceled", err)
	}

	for i := range maxSHA1CacheEntries {
		be.sha1Cache[fmt.Sprintf("cached-%d", i)] = sha1CacheEntry{size: 1, mtime: int64(i), sha1: "cached"}
	}
	if _, err := be.ComputeSHA1(context.Background(), storage.BackendRef{Path: filePath}); err != nil {
		t.Fatal(err)
	}
	if got := len(be.sha1Cache); got > maxSHA1CacheEntries {
		t.Fatalf("SHA1 cache grew to %d entries, cap is %d", got, maxSHA1CacheEntries)
	}
}

func TestLocalSHA1CacheCustomLimitAndLookup(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	filePath := filepath.Join(root, "movie.mkv")
	if err := os.WriteFile(filePath, []byte("initial-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	be := NewLocalBackend([]string{root}, dataDir)
	be.SetSHA1CacheMaxEntries(4)
	ref := storage.BackendRef{Path: filePath}

	if _, hit := be.LookupCachedSHA1(ref); hit {
		t.Fatal("expected cold cache miss before hashing")
	}
	sum, err := be.ComputeSHA1(context.Background(), ref)
	if err != nil || sum == "" {
		t.Fatalf("ComputeSHA1 failed: sum=%q err=%v", sum, err)
	}
	cachedSum, hit := be.LookupCachedSHA1(ref)
	if !hit || cachedSum != sum {
		t.Fatalf("LookupCachedSHA1 = (%q, %v), want (%q, true)", cachedSum, hit, sum)
	}

	// Changing file size invalidates cache lookup.
	if err := os.WriteFile(filePath, []byte("updated-bytes-longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, hit := be.LookupCachedSHA1(ref); hit {
		t.Fatal("expected cache miss after file content/size changed")
	}

	// Custom cap prunes entries down to limit.
	for i := range 10 {
		be.sha1Cache[fmt.Sprintf("k-%d", i)] = sha1CacheEntry{size: 1, mtime: int64(i), sha1: "X"}
	}
	be.SetSHA1CacheMaxEntries(3)
	if got := len(be.sha1Cache); got != 3 {
		t.Fatalf("cache len after SetSHA1CacheMaxEntries(3) = %d, want 3", got)
	}
}
