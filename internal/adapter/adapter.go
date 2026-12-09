package adapter

import (
	"context"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// Entry represents a single file or directory returned by a Backend listing or stat call.
type Entry struct {
	StableKey  string
	BackendRef storage.BackendRef
	Name       string
	Kind       string // file | dir
	Size       int64
	Mtime      string
	SHA1       string
}

// OpResult captures the verified actual state after a mutating backend operation.
type OpResult struct {
	Actual        storage.JournalRef
	RemoteRenamed bool
}

// Backend abstracts read and write operations over local NAS directories or 115 cloud storage.
type Backend interface {
	Kind() string // local | p115
	ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error)
	Stat(ctx context.Context, ref storage.BackendRef) (Entry, bool, error)
	EnsureDir(ctx context.Context, rootRef storage.BackendRef, relPath string) (storage.BackendRef, error)
	MoveRename(ctx context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (OpResult, error)
	DeleteEmptyDir(ctx context.Context, ref storage.BackendRef) error
	Purge(ctx context.Context, ref storage.BackendRef) error
	ComputeSHA1(ctx context.Context, ref storage.BackendRef) (string, error)
}
