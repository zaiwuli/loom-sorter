package adapter

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/cd2"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const defaultCD2DirCacheTTL = 60 * time.Second

type cachedCD2Dir struct {
	entries   []Entry
	expiresAt time.Time
}

// CD2Backend adapts a CloudDrive2 gRPC client into the unified Backend interface.
// Reads hit local memory cache first and CD2's built-in directory cache second (forceRefresh=false),
// while writes run purely in-cloud (MoveFile/RenameFile/CreateFolder) with anti-overwrite checks and pacing.
type CD2Backend struct {
	Client      *cd2.Client
	RootPath    string
	DirCacheTTL time.Duration

	cacheMu  sync.RWMutex
	dirCache map[string]cachedCD2Dir
}

// NewCD2Backend creates a CloudDrive2 gRPC backend adapter.
func NewCD2Backend(client *cd2.Client, rootPath string) *CD2Backend {
	return &CD2Backend{
		Client:      client,
		RootPath:    CleanCD2Path(rootPath),
		DirCacheTTL: defaultCD2DirCacheTTL,
		dirCache:    make(map[string]cachedCD2Dir),
	}
}

func (c *CD2Backend) Kind() string { return "cd2" }

// CleanCD2Path normalizes a POSIX CloudDrive2 path (always starts with "/", no trailing slash except "/").
func CleanCD2Path(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func (c *CD2Backend) cacheTTL() time.Duration {
	if c.DirCacheTTL > 0 {
		return c.DirCacheTTL
	}
	return defaultCD2DirCacheTTL
}

func (c *CD2Backend) getCachedDir(dirPath string) ([]Entry, bool) {
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if c.dirCache == nil {
		return nil, false
	}
	item, ok := c.dirCache[dirPath]
	if !ok || time.Now().After(item.expiresAt) {
		return nil, false
	}
	cp := make([]Entry, len(item.entries))
	copy(cp, item.entries)
	return cp, true
}

func (c *CD2Backend) putCachedDir(dirPath string, entries []Entry) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.dirCache == nil {
		c.dirCache = make(map[string]cachedCD2Dir)
	}
	cp := make([]Entry, len(entries))
	copy(cp, entries)
	c.dirCache[dirPath] = cachedCD2Dir{
		entries:   cp,
		expiresAt: time.Now().Add(c.cacheTTL()),
	}
}

// InvalidateDirCache drops cached directory listings for one or more POSIX paths (empty clears all).
func (c *CD2Backend) InvalidateDirCache(paths ...string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.dirCache == nil {
		return
	}
	if len(paths) == 0 {
		clear(c.dirCache)
		return
	}
	for _, p := range paths {
		if strings.TrimSpace(p) != "" {
			delete(c.dirCache, CleanCD2Path(p))
		}
	}
}

func mapCD2File(parentDir string, f cd2.CloudFile) Entry {
	full := CleanCD2Path(f.FullPathName)
	if f.FullPathName == "" {
		full = CleanCD2Path(path.Join(parentDir, f.Name))
	}
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = path.Base(full)
	}
	parent := CleanCD2Path(path.Dir(full))
	kind := "file"
	if f.IsDirectory || f.FileType == 0 {
		kind = "dir"
	}
	mt := ""
	if !f.WriteTime.IsZero() {
		mt = id.FormatUTC(f.WriteTime)
	}
	stable := "cd2:" + full
	if strings.TrimSpace(f.ID) != "" {
		stable = "cd2:" + strings.TrimSpace(f.ID)
	}
	return Entry{
		StableKey: stable,
		BackendRef: storage.BackendRef{
			Path:      full,
			ParentCID: parent,
		},
		Name:  name,
		Kind:  kind,
		Size:  f.Size,
		Mtime: mt,
		SHA1:  strings.ToUpper(strings.TrimSpace(f.SHA1())),
	}
}

// ListDirWithOptions lists a CD2 directory; forceRefresh=false uses local cache then CD2 cache.
func (c *CD2Backend) ListDirWithOptions(ctx context.Context, dirRef storage.BackendRef, forceRefresh bool) ([]Entry, error) {
	if c.Client == nil {
		return nil, errors.New("CD2_NOT_CONNECTED")
	}
	dirPath := CleanCD2Path(dirRef.Path)
	if !forceRefresh {
		if cached, ok := c.getCachedDir(dirPath); ok {
			return cached, nil
		}
	}
	files, err := c.Client.GetSubFiles(ctx, dirPath, forceRefresh)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(files))
	for _, f := range files {
		if strings.TrimSpace(f.Name) == "" && strings.TrimSpace(f.FullPathName) == "" {
			continue
		}
		out = append(out, mapCD2File(dirPath, f))
	}
	c.putCachedDir(dirPath, out)
	return out, nil
}

// ListDir implements Backend using cache-first mode (forceRefresh=false) to minimize upstream cloud requests.
func (c *CD2Backend) ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error) {
	return c.ListDirWithOptions(ctx, dirRef, false)
}

// Stat checks the parent directory cache first, then calls FindFileByPath on CD2.
func (c *CD2Backend) Stat(ctx context.Context, ref storage.BackendRef) (Entry, bool, error) {
	if c.Client == nil {
		return Entry{}, false, errors.New("CD2_NOT_CONNECTED")
	}
	target := CleanCD2Path(ref.Path)
	parent := CleanCD2Path(path.Dir(target))
	if entries, ok := c.getCachedDir(parent); ok {
		for _, e := range entries {
			if CleanCD2Path(e.BackendRef.Path) == target {
				return e, true, nil
			}
		}
	}
	cf, exists, err := c.Client.FindFileByPath(ctx, "", target)
	if err != nil {
		return Entry{}, false, err
	}
	if !exists {
		return Entry{}, false, nil
	}
	return mapCD2File(parent, cf), true, nil
}

// EnsureDir creates nested POSIX directories under rootRef.Path on CD2 if missing.
func (c *CD2Backend) EnsureDir(ctx context.Context, rootRef storage.BackendRef, relPath string) (storage.BackendRef, error) {
	if c.Client == nil {
		return storage.BackendRef{}, errors.New("CD2_NOT_CONNECTED")
	}
	cur := CleanCD2Path(rootRef.Path)
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	if clean == "." || clean == "/" || clean == "" {
		return storage.BackendRef{Path: cur, ParentCID: CleanCD2Path(path.Dir(cur))}, nil
	}
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return storage.BackendRef{}, errors.New("INVALID_RELATIVE_PATH")
		}
		next := CleanCD2Path(path.Join(cur, seg))
		if existing, exists, err := c.Stat(ctx, storage.BackendRef{Path: next}); err == nil && exists {
			if existing.Kind != "dir" {
				return storage.BackendRef{}, fmt.Errorf("TARGET_EXISTS_FILE: %s", next)
			}
			cur = next
			continue
		}
		if _, err := c.Client.CreateFolder(ctx, cur, seg); err != nil {
			// Tolerate concurrent creation if folder already exists now.
			if existing, exists, statErr := c.Stat(ctx, storage.BackendRef{Path: next}); statErr == nil && exists && existing.Kind == "dir" {
				cur = next
				continue
			}
			return storage.BackendRef{}, err
		}
		c.InvalidateDirCache(cur)
		cur = next
	}
	return storage.BackendRef{Path: cur, ParentCID: CleanCD2Path(path.Dir(cur))}, nil
}

// MoveRename performs a pure in-cloud MoveFile and/or RenameFile on CD2 without ever overwriting existing targets.
func (c *CD2Backend) MoveRename(ctx context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (OpResult, error) {
	if c.Client == nil {
		return OpResult{}, errors.New("CD2_NOT_CONNECTED")
	}
	srcPath := CleanCD2Path(src.Path)
	if srcPath == "/" {
		return OpResult{}, errors.New("CD2_INVALID_SRC_PATH")
	}
	srcParent := CleanCD2Path(path.Dir(srcPath))
	srcName := path.Base(srcPath)

	dstDir := CleanCD2Path(dstParent.Path)
	if strings.TrimSpace(dstParent.Path) == "" {
		dstDir = srcParent
	}
	finalName := strings.TrimSpace(dstName)
	if finalName == "" {
		finalName = srcName
	}
	if finalName == "." || finalName == ".." || strings.ContainsAny(finalName, "/\\") {
		return OpResult{}, fmt.Errorf("INVALID_DST_NAME: %s", finalName)
	}
	finalPath := CleanCD2Path(path.Join(dstDir, finalName))

	if finalPath == srcPath {
		return OpResult{
			Actual: storage.JournalRef{Ref: finalPath, Parent: dstDir, Name: finalName},
		}, nil
	}

	// Strict anti-overwrite check (fail-closed) before mutating remote cloud state.
	if _, exists, err := c.Stat(ctx, storage.BackendRef{Path: finalPath}); err != nil {
		return OpResult{}, err
	} else if exists {
		return OpResult{}, fmt.Errorf("TARGET_EXISTS: %s", finalPath)
	}
	if dstDir != srcParent && finalName != srcName {
		stagingPath := CleanCD2Path(path.Join(dstDir, srcName))
		if _, exists, err := c.Stat(ctx, storage.BackendRef{Path: stagingPath}); err != nil {
			return OpResult{}, err
		} else if exists {
			return OpResult{}, fmt.Errorf("TARGET_EXISTS: %s", stagingPath)
		}
	}

	curPath := srcPath
	moved := false
	if dstDir != srcParent {
		if _, err := c.Client.MoveFile(ctx, []string{curPath}, dstDir, cd2.ConflictSkip); err != nil {
			return OpResult{}, err
		}
		curPath = CleanCD2Path(path.Join(dstDir, srcName))
		moved = true
	}
	if finalName != srcName {
		if _, err := c.Client.RenameFile(ctx, curPath, finalName); err != nil {
			if moved {
				c.InvalidateDirCache(srcParent, dstDir)
				return OpResult{}, &AdapterError{Code: "MOVE_RENAME_PARTIAL", Uncertain: true, Message: err.Error()}
			}
			return OpResult{}, err
		}
		curPath = finalPath
	}

	c.InvalidateDirCache(srcParent, dstDir)
	return OpResult{
		Actual: storage.JournalRef{
			Ref:    curPath,
			Parent: dstDir,
			Name:   finalName,
		},
	}, nil
}

// DeleteEmptyDir verifies the CD2 directory is empty before deleting it.
func (c *CD2Backend) DeleteEmptyDir(ctx context.Context, ref storage.BackendRef) error {
	if c.Client == nil {
		return errors.New("CD2_NOT_CONNECTED")
	}
	dirPath := CleanCD2Path(ref.Path)
	entries, err := c.ListDirWithOptions(ctx, storage.BackendRef{Path: dirPath}, true)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return errors.New("DIR_NOT_EMPTY")
	}
	if _, err := c.Client.DeleteFile(ctx, dirPath); err != nil {
		return err
	}
	c.InvalidateDirCache(dirPath, CleanCD2Path(path.Dir(dirPath)))
	return nil
}

// Purge permanently deletes a trashed directory or file on CD2 (only invoked by explicit purge plans).
func (c *CD2Backend) Purge(ctx context.Context, ref storage.BackendRef) error {
	if c.Client == nil {
		return errors.New("CD2_NOT_CONNECTED")
	}
	target := CleanCD2Path(ref.Path)
	if target == "/" || !strings.Contains(target, "/.sorter-trash/") || strings.HasSuffix(target, "/.sorter-trash") {
		return fmt.Errorf("PURGE_RESTRICTED_TO_SORTER_TRASH: %s", target)
	}
	if _, err := c.Client.DeleteFilePermanently(ctx, target); err != nil {
		return fmt.Errorf("cd2 permanent delete failed (refusing silent downgrade): %w", err)
	}
	c.InvalidateDirCache(target, CleanCD2Path(path.Dir(target)))
	return nil
}

// ComputeSHA1 intentionally refuses to download cloud bytes; CD2 supplies SHA1 directly via CloudFile.fileHashes.
func (c *CD2Backend) ComputeSHA1(_ context.Context, ref storage.BackendRef) (string, error) {
	return "", fmt.Errorf("cd2 SHA1 comes from cloud metadata only; downloading bytes is disabled (%s)", ref.Path)
}
