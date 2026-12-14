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
