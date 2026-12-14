package adapter

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

var forbiddenSystemRoots = []string{
	"/etc", "/proc", "/sys", "/dev", "/root", "/bin", "/sbin", "/usr", "/lib", "/var",
}

const maxSHA1CacheEntries = 8192

type sha1CacheEntry struct {
	size  int64
	mtime int64
	sha1  string
}

// LocalBackend implements Backend over local NAS directories with EvalSymlinks hard-root sandboxing (S-SEC-01).
type LocalBackend struct {
	allowedRoots []string
	dataDir      string
	cacheMu      sync.RWMutex
	maxSHA1Cache int
	sha1Cache    map[string]sha1CacheEntry
}

// NewLocalBackend creates a sandboxed local backend limited to allowedRoots and excluding dataDir.
func NewLocalBackend(allowedRoots []string, dataDir string) *LocalBackend {
	cleaned := make([]string, 0, len(allowedRoots))
	for _, r := range allowedRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if abs, err := filepath.Abs(r); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				abs = real
			}
			cleaned = append(cleaned, filepath.Clean(abs))
		}
	}
	absData := ""
	if strings.TrimSpace(dataDir) != "" {
		if a, err := filepath.Abs(dataDir); err == nil {
			if real, err := filepath.EvalSymlinks(a); err == nil {
				a = real
			}
			absData = filepath.Clean(a)
		}
	}
	return &LocalBackend{
		allowedRoots: cleaned,
		dataDir:      absData,
		maxSHA1Cache: maxSHA1CacheEntries,
		sha1Cache:    make(map[string]sha1CacheEntry),
	}
}

// SetSHA1CacheMaxEntries configures the upper bound of the in-memory SHA1 cache.
func (l *LocalBackend) SetSHA1CacheMaxEntries(maxEntries int) {
	if maxEntries <= 0 {
		return
	}
	l.cacheMu.Lock()
	defer l.cacheMu.Unlock()
	l.maxSHA1Cache = maxEntries
	for len(l.sha1Cache) > l.maxSHA1Cache {
		for cachedPath := range l.sha1Cache {
			delete(l.sha1Cache, cachedPath)
			break
		}
	}
}

func (l *LocalBackend) effectiveSHA1CacheMaxLocked() int {
	if l.maxSHA1Cache <= 0 {
		return maxSHA1CacheEntries
	}
	return l.maxSHA1Cache
}

// LookupCachedSHA1 returns a cached SHA1 digest when the file's size and mtime
// still match, avoiding disk reads and per-pass hash byte budget consumption.
func (l *LocalBackend) LookupCachedSHA1(ref storage.BackendRef) (string, bool) {
	p, err := l.ValidatePath(ref.Path)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return "", false
	}
	l.cacheMu.RLock()
	cached, ok := l.sha1Cache[p]
	l.cacheMu.RUnlock()
	if ok && cached.size == info.Size() && cached.mtime == info.ModTime().UnixNano() {
		return cached.sha1, true
	}
	return "", false
}

func (l *LocalBackend) Kind() string { return "local" }

// ValidatePath resolves symlinks on the target (or deepest existing ancestor) and ensures containment inside allowedRoots.
func (l *LocalBackend) ValidatePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", errors.New("INVALID_PATH")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("INVALID_PATH: %w", err)
	}
	resolved, err := evalSymlinksDeepest(abs)
	if err != nil {
		return "", fmt.Errorf("PATH_SANDBOX_ERROR: %w", err)
	}
	cleanSlash := filepath.ToSlash(resolved)
	for _, sysRoot := range forbiddenSystemRoots {
		if cleanSlash == sysRoot || strings.HasPrefix(cleanSlash, sysRoot+"/") {
			return "", fmt.Errorf("FORBIDDEN_SYSTEM_PATH: %s", sysRoot)
		}
	}
	if l.dataDir != "" && isWithinRoot(resolved, l.dataDir) {
		return "", errors.New("FORBIDDEN_DATA_DIR")
	}
	if len(l.allowedRoots) == 0 {
		return "", errors.New("NO_ALLOWED_ROOTS_CONFIGURED")
	}
	ok := false
	for _, root := range l.allowedRoots {
		if isWithinRoot(resolved, root) {
			ok = true
			break
		}
	}
	if !ok {
		return "", fmt.Errorf("PATH_OUTSIDE_ALLOWED_ROOTS: %s", resolved)
	}
	return resolved, nil
}

func evalSymlinksDeepest(abs string) (string, error) {
	abs = filepath.Clean(abs)
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(real), nil
	}
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func isWithinRoot(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (l *LocalBackend) ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error) {
	dirPath, err := l.ValidatePath(dirRef.Path)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(entries))
	for _, de := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Skip symlinks to prevent symlink escape (S-SEC-01)
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(dirPath, de.Name())
		kind := "file"
		if de.IsDir() {
			kind = "dir"
		}
		out = append(out, Entry{
			StableKey:  "local:" + filepath.ToSlash(full),
			BackendRef: storage.BackendRef{Path: full, ParentCID: dirPath},
			Name:       de.Name(),
			Kind:       kind,
			Size:       info.Size(),
			Mtime:      id.FormatUTC(info.ModTime()),
		})
	}
	return out, nil
}

func (l *LocalBackend) Stat(_ context.Context, ref storage.BackendRef) (Entry, bool, error) {
	p, err := l.ValidatePath(ref.Path)
	if err != nil {
		return Entry{}, false, err
	}
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Entry{}, false, errors.New("SYMLINK_REJECTED")
	}
	kind := "file"
	if info.IsDir() {
		kind = "dir"
	}
	return Entry{
		StableKey:  "local:" + filepath.ToSlash(p),
		BackendRef: storage.BackendRef{Path: p, ParentCID: filepath.Dir(p)},
		Name:       info.Name(),
		Kind:       kind,
		Size:       info.Size(),
		Mtime:      id.FormatUTC(info.ModTime()),
	}, true, nil
}

func (l *LocalBackend) EnsureDir(_ context.Context, rootRef storage.BackendRef, relPath string) (storage.BackendRef, error) {
	base, err := l.ValidatePath(rootRef.Path)
	if err != nil {
		return storage.BackendRef{}, err
	}
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if cleanRel == "." || cleanRel == "" {
		return storage.BackendRef{Path: base}, nil
	}
	if filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
		return storage.BackendRef{}, errors.New("INVALID_RELATIVE_PATH")
	}
	full := filepath.Join(base, cleanRel)
	validated, err := l.ValidatePath(full)
	if err != nil {
		return storage.BackendRef{}, err
	}
	if err := os.MkdirAll(validated, 0o755); err != nil {
		return storage.BackendRef{}, err
	}
	return storage.BackendRef{Path: validated, ParentCID: filepath.Dir(validated)}, nil
}

func (l *LocalBackend) MoveRename(_ context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (OpResult, error) {
	srcPath, err := l.ValidatePath(src.Path)
	if err != nil {
		return OpResult{}, err
	}
	dstDir, err := l.ValidatePath(dstParent.Path)
	if err != nil {
		return OpResult{}, err
	}
	if dstName == "" || strings.ContainsAny(dstName, `/\`) || dstName == "." || dstName == ".." {
		return OpResult{}, errors.New("INVALID_TARGET_NAME")
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return OpResult{}, err
	}
	dstPath, err := l.ValidatePath(filepath.Join(dstDir, dstName))
	if err != nil {
		return OpResult{}, err
	}
	if _, err := os.Lstat(dstPath); err == nil {
		return OpResult{}, errors.New("TARGET_EXISTS")
	}
	if err := os.Rename(srcPath, dstPath); err != nil {
		// Cross-device fallback for files
		if cpErr := copyAndRemove(srcPath, dstPath); cpErr != nil {
			return OpResult{}, fmt.Errorf("move failed: %w (fallback: %v)", err, cpErr)
		}
	}
	return OpResult{
		Actual: storage.JournalRef{
			Ref:    dstPath,
			Parent: dstDir,
			Name:   dstName,
		},
	}, nil
}

func copyAndRemove(srcPath, dstPath string) error {
	info, err := os.Lstat(srcPath)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return errors.New("cross-device directory move unsupported")
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dstPath + ".sorter-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Remove(srcPath)
}

func (l *LocalBackend) DeleteEmptyDir(_ context.Context, ref storage.BackendRef) error {
	p, err := l.ValidatePath(ref.Path)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(entries) > 0 {
		return errors.New("DIR_NOT_EMPTY")
	}
	return os.Remove(p)
}

func (l *LocalBackend) Purge(_ context.Context, ref storage.BackendRef) error {
	p, err := l.ValidatePath(ref.Path)
	if err != nil {
		return err
	}
	// Safety invariant: Purge ONLY operates inside .sorter-trash (S-SAF-07).
	if !strings.Contains(filepath.ToSlash(p), "/.sorter-trash/") {
		return errors.New("PURGE_RESTRICTED_TO_SORTER_TRASH")
	}
	return os.RemoveAll(p)
}

func (l *LocalBackend) ComputeSHA1(ctx context.Context, ref storage.BackendRef) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p, err := l.ValidatePath(ref.Path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return "", err
	}
	l.cacheMu.RLock()
	cached, ok := l.sha1Cache[p]
	l.cacheMu.RUnlock()
	if ok && cached.size == info.Size() && cached.mtime == info.ModTime().UnixNano() {
		return cached.sha1, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			if _, err := h.Write(buf[:n]); err != nil {
				return "", err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}
	sum := strings.ToUpper(hex.EncodeToString(h.Sum(nil)))
	l.cacheMu.Lock()
	limit := l.effectiveSHA1CacheMaxLocked()
	if _, exists := l.sha1Cache[p]; !exists && len(l.sha1Cache) >= limit {
		for cachedPath := range l.sha1Cache {
			delete(l.sha1Cache, cachedPath)
			break
		}
	}
	l.sha1Cache[p] = sha1CacheEntry{size: info.Size(), mtime: info.ModTime().UnixNano(), sha1: sum}
	l.cacheMu.Unlock()
	return sum, nil
}
