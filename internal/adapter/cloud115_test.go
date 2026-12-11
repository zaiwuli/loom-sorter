package adapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

func TestCloud115StatParentCacheAndInvalidation(t *testing.T) {
	be := NewCloud115Backend("", "")
	be.DirCacheTTL = 30 * time.Second

	// Seed parent directory cache without needing live 115 client
	be.putCachedDir("parent1", []Entry{
		{
			StableKey: "p115:f1",
			BackendRef: storage.BackendRef{
				FID:       "f1",
				ParentCID: "parent1",
			},
			Name: "movie.mp4",
			Kind: "file",
			Size: 1024,
		},
	}, nil)

	st, ok, err := be.Stat(context.Background(), storage.BackendRef{FID: "f1", ParentCID: "parent1"})
	if err != nil || !ok {
		t.Fatalf("expected cache hit, got ok=%v err=%v", ok, err)
	}
	if st.Name != "movie.mp4" {
		t.Fatalf("unexpected entry name: %q", st.Name)
	}

	// Missing FID inside cached parent should return (zero, false, nil) without calling 115
	_, ok, err = be.Stat(context.Background(), storage.BackendRef{FID: "missing", ParentCID: "parent1"})
	if err != nil || ok {
		t.Fatalf("expected cached miss, got ok=%v err=%v", ok, err)
	}

	// After invalidation, Stat attempts live ListDir -> fails with P115_NOT_CONNECTED (no Loom URL)
	be.InvalidateDirCache("parent1")
	_, _, err = be.Stat(context.Background(), storage.BackendRef{FID: "f1", ParentCID: "parent1"})
	var aErr *AdapterError
	if !errors.As(err, &aErr) || aErr.Code != "P115_NOT_CONNECTED" {
		t.Fatalf("expected P115_NOT_CONNECTED AdapterError after invalidation, got %T %+v", err, err)
	}
}
