package adapter

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/p115"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const defaultDirCacheTTL = 20 * time.Second

type cachedDirListing struct {
	entries     []Entry
	breadcrumbs []p115.PathSegment
	expiresAt   time.Time
}

// Cloud115Backend adapts p115.Client + p115.Gateway into the unified Backend interface.
type Cloud115Backend struct {
	Client      *p115.Client
	Gateway     *p115.Gateway
	DirCacheTTL time.Duration

	cacheMu  sync.RWMutex
	dirCache map[string]cachedDirListing
}

// NewCloud115Backend creates a 115 backend adapter with parent-directory Stat() caching.
func NewCloud115Backend(client *p115.Client, gw *p115.Gateway) *Cloud115Backend {
	return &Cloud115Backend{
		Client:      client,
		Gateway:     gw,
		DirCacheTTL: defaultDirCacheTTL,
		dirCache:    make(map[string]cachedDirListing),
	}
}

func (c *Cloud115Backend) Kind() string { return "p115" }

func (c *Cloud115Backend) cacheTTL() time.Duration {
	if c.DirCacheTTL > 0 {
		return c.DirCacheTTL
	}
	return defaultDirCacheTTL
}

func (c *Cloud115Backend) getCachedDir(cid string) ([]Entry, []p115.PathSegment, bool) {
	c.cacheMu.RLock()
	defer c.cacheMu.RUnlock()
	if c.dirCache == nil {
		return nil, nil, false
	}
	item, ok := c.dirCache[cid]
	if !ok || time.Now().After(item.expiresAt) {
		return nil, nil, false
	}
	entriesCopy := make([]Entry, len(item.entries))
	copy(entriesCopy, item.entries)
	bcCopy := make([]p115.PathSegment, len(item.breadcrumbs))
	copy(bcCopy, item.breadcrumbs)
	return entriesCopy, bcCopy, true
}

func (c *Cloud115Backend) putCachedDir(cid string, entries []Entry, breadcrumbs []p115.PathSegment) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.dirCache == nil {
		c.dirCache = make(map[string]cachedDirListing)
	}
	entriesCopy := make([]Entry, len(entries))
	copy(entriesCopy, entries)
	bcCopy := make([]p115.PathSegment, len(breadcrumbs))
	copy(bcCopy, breadcrumbs)
	c.dirCache[cid] = cachedDirListing{
		entries:     entriesCopy,
		breadcrumbs: bcCopy,
		expiresAt:   time.Now().Add(c.cacheTTL()),
	}
}

// InvalidateDirCache drops cached parent-directory entries for one or more CIDs (empty clears all).
func (c *Cloud115Backend) InvalidateDirCache(cids ...string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.dirCache == nil {
		return
	}
	if len(cids) == 0 {
		clear(c.dirCache)
		return
	}
	for _, cid := range cids {
		cid = strings.TrimSpace(cid)
		if cid != "" {
			delete(c.dirCache, cid)
		}
	}
}

func (c *Cloud115Backend) run(ctx context.Context, prio p115.Priority, fn func(context.Context) error) error {
	if c.Client == nil {
		return errors.New("P115_NOT_CONNECTED")
	}
	if c.Gateway != nil {
		if err := c.Gateway.Acquire(ctx, prio); err != nil {
			return err
		}
	}
	return fn(ctx)
}

func normalizeCID(ref storage.BackendRef) string {
	cid := strings.TrimSpace(ref.FID)
	if cid == "" {
		cid = strings.TrimPrefix(strings.TrimSpace(ref.Path), "cid:")
	}
	if cid == "" {
		cid = "0"
	}
	return cid
}

// ListDirWithBreadcrumbs lists all entries in a 115 directory, returns its breadcrumbs, and populates the parent cache.
func (c *Cloud115Backend) ListDirWithBreadcrumbs(ctx context.Context, dirRef storage.BackendRef) ([]Entry, []p115.PathSegment, error) {
	cid := normalizeCID(dirRef)
	var out []Entry
	var breadcrumbs []p115.PathSegment
	offset := 0
	for range 50 {
		var page p115.FilePage
		err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			var e error
			page, e = c.Client.Files(ctx, cid, offset)
			return e
		})
		if err != nil {
			return nil, nil, err
		}
		if len(breadcrumbs) == 0 && len(page.Breadcrumbs) > 0 {
			breadcrumbs = page.Breadcrumbs
		}
		for _, f := range page.Files {
			kind := "file"
			if f.IsDir {
				kind = "dir"
			}
			mt := ""
			if f.ModTime > 0 {
				mt = id.FormatUTC(time.Unix(f.ModTime, 0))
			}
			out = append(out, Entry{
				StableKey: "p115:" + f.FID,
				BackendRef: storage.BackendRef{
					FID:       f.FID,
					ParentCID: cid,
					PickCode:  f.Pickcode,
				},
				Name:  f.Name,
				Kind:  kind,
				Size:  f.Size,
				Mtime: mt,
				SHA1:  strings.ToUpper(f.SHA1),
			})
		}
		if page.NextOffset == nil {
			break
		}
		offset = *page.NextOffset
	}
	c.putCachedDir(cid, out, breadcrumbs)
	return out, breadcrumbs, nil
}

func (c *Cloud115Backend) ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error) {
	entries, _, err := c.ListDirWithBreadcrumbs(ctx, dirRef)
	return entries, err
}

// Stat checks the parent directory cache before issuing a 115 Files() listing call.
func (c *Cloud115Backend) Stat(ctx context.Context, ref storage.BackendRef) (Entry, bool, error) {
	parentCID := strings.TrimSpace(ref.ParentCID)
	if parentCID == "" {
		return Entry{}, false, errors.New("P115_PARENT_CID_REQUIRED")
	}
	entries, _, ok := c.getCachedDir(parentCID)
	if !ok {
		var err error
		entries, err = c.ListDir(ctx, storage.BackendRef{FID: parentCID})
		if err != nil {
			return Entry{}, false, err
		}
	}
	for _, e := range entries {
		if ref.FID != "" && e.BackendRef.FID == ref.FID {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

func (c *Cloud115Backend) EnsureDir(ctx context.Context, rootRef storage.BackendRef, relPath string) (storage.BackendRef, error) {
	cur := normalizeCID(rootRef)
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	if clean == "." || clean == "/" || clean == "" {
		return storage.BackendRef{FID: cur}, nil
	}
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return storage.BackendRef{}, errors.New("INVALID_RELATIVE_PATH")
		}
		parentBefore := cur
		var nextCID string
		err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			var e error
			nextCID, e = c.Client.EnsureFolder(ctx, cur, seg)
			return e
		})
		if err != nil {
			return storage.BackendRef{}, err
		}
		c.InvalidateDirCache(parentBefore)
		cur = nextCID
	}
	return storage.BackendRef{FID: cur}, nil
}

func (c *Cloud115Backend) MoveRename(ctx context.Context, src storage.BackendRef, dstParent storage.BackendRef, dstName string) (OpResult, error) {
	if src.FID == "" {
		return OpResult{}, errors.New("P115_FID_REQUIRED")
	}
	dstCID := strings.TrimSpace(dstParent.FID)
	if dstCID == "" {
		dstCID = src.ParentCID
	}
	if dstCID != "" && dstCID != src.ParentCID {
		if err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			return c.Client.BatchMove(ctx, src.ParentCID, []string{src.FID}, dstCID)
		}); err != nil {
			return OpResult{}, err
		}
	}
	if dstName != "" {
		if err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			return c.Client.BatchRename(ctx, dstCID, map[string]string{src.FID: dstName})
		}); err != nil {
			return OpResult{}, err
		}
	}
	// Invalidate affected parent caches so readback sees the updated remote state.
	c.InvalidateDirCache(src.ParentCID, dstCID)

	// Readback verification to capture REMOTE_RENAMED if 115 appended a suffix.
	actualName := dstName
	remoteRenamed := false
	if st, ok, err := c.Stat(ctx, storage.BackendRef{FID: src.FID, ParentCID: dstCID}); err == nil && ok {
		if dstName != "" && st.Name != dstName {
			remoteRenamed = true
		}
		actualName = st.Name
	}
	return OpResult{
		Actual: storage.JournalRef{
			Ref:    "fid:" + src.FID,
			Parent: "fid:" + dstCID,
			Name:   actualName,
		},
		RemoteRenamed: remoteRenamed,
	}, nil
}

func (c *Cloud115Backend) DeleteEmptyDir(ctx context.Context, ref storage.BackendRef) error {
	if ref.FID == "" {
		return errors.New("P115_FID_REQUIRED")
	}
	var page p115.FilePage
	err := c.run(ctx, p115.P2Background, func(ctx context.Context) error {
		var e error
		page, e = c.Client.Files(ctx, ref.FID, 0)
		return e
	})
	if err != nil {
		return err
	}
	if len(page.Files) > 0 {
		return errors.New("DIR_NOT_EMPTY")
	}
	err = c.run(ctx, p115.P2Background, func(ctx context.Context) error {
		return c.Client.BatchDelete(ctx, ref.ParentCID, []string{ref.FID})
	})
	if err == nil {
		c.InvalidateDirCache(ref.ParentCID, ref.FID)
	}
	return err
}

func (c *Cloud115Backend) Purge(ctx context.Context, ref storage.BackendRef) error {
	if ref.FID == "" {
		return errors.New("P115_FID_REQUIRED")
	}
	err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
		return c.Client.BatchDelete(ctx, ref.ParentCID, []string{ref.FID})
	})
	if err == nil {
		c.InvalidateDirCache(ref.ParentCID, ref.FID)
	}
	return err
}

func (c *Cloud115Backend) ComputeSHA1(_ context.Context, ref storage.BackendRef) (string, error) {
	return "", fmt.Errorf("p115 SHA1 is provided by directory listing (fid=%s)", ref.FID)
}
