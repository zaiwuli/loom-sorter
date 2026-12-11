package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// PathSegment mirrors Loom p115.PathSegment (cid/name) for breadcrumb display.
type PathSegment struct {
	CID  string `json:"cid"`
	Name string `json:"name"`
}

const defaultDirCacheTTL = 20 * time.Second

const (
	linkP115PriorityInteractive = "interactive"
	linkP115PriorityTask        = "task"
	linkP115PriorityBackground  = "background"
)

// Cloud115Backend is the Backend implementation that talks to Loom's
// /api/v1/link/p115/* API instead of the 115 cloud directly. Loom owns the
// 115 connection, request governor (budget) and circuit breaker; this
// backend only maps the Backend interface onto those endpoints, preserving
// the parent-directory cache semantics the old direct client had.
type Cloud115Backend struct {
	BaseURL     string
	Secret      string
	HTTPClient  *http.Client
	DirCacheTTL time.Duration

	cacheMu  sync.RWMutex
	dirCache map[string]cachedDirListing
}

type cachedDirListing struct {
	entries     []Entry
	breadcrumbs []PathSegment
	expiresAt   time.Time
}

func NewCloud115Backend(loomURL, secret string) *Cloud115Backend {
	return &Cloud115Backend{
		BaseURL:     strings.TrimRight(strings.TrimSpace(loomURL), "/"),
		Secret:      secret,
		HTTPClient:  &http.Client{},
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

func (c *Cloud115Backend) getCachedDir(cid string) ([]Entry, []PathSegment, bool) {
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
	bcCopy := make([]PathSegment, len(item.breadcrumbs))
	copy(bcCopy, item.breadcrumbs)
	return entriesCopy, bcCopy, true
}

func (c *Cloud115Backend) putCachedDir(cid string, entries []Entry, breadcrumbs []PathSegment) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.dirCache == nil {
		c.dirCache = make(map[string]cachedDirListing)
	}
	entriesCopy := make([]Entry, len(entries))
	copy(entriesCopy, entries)
	bcCopy := make([]PathSegment, len(breadcrumbs))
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

type linkP115ErrorBody struct {
	OK *bool `json:"ok"`
	Error struct {
		Code       string `json:"code"`
		Step       string `json:"step"`
		RemoteCode string `json:"remote_code"`
		Uncertain  bool   `json:"uncertain"`
		Message    string `json:"message"`
	} `json:"error"`
}

// doJSON performs one link/p115 call. Transport failures on writes surface as
// Uncertain AdapterErrors so executor rollback semantics survive the network
// hop; caller-context cancellation is returned as-is.
func (c *Cloud115Backend) doJSON(ctx context.Context, method, urlPath string, query url.Values, body any, write bool, timeout time.Duration) ([]byte, error) {
	if c.BaseURL == "" {
		return nil, &AdapterError{Code: "P115_NOT_CONNECTED"}
	}
	fullURL := c.BaseURL + urlPath
	if len(query) > 0 {
		fullURL += "?" + query.Encode()
	}
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, method, fullURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Secret != "" {
		req.Header.Set("X-Link-Secret", c.Secret)
	}
	client := c.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		code := "LOOM_LINK_UNAVAILABLE"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "LOOM_LINK_TIMEOUT"
		}
		return nil, &AdapterError{Code: code, Uncertain: write}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, &AdapterError{Code: "LOOM_LINK_READ_FAILED", Uncertain: write}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var eb linkP115ErrorBody
		if jerr := json.Unmarshal(raw, &eb); jerr == nil && eb.Error.Code != "" {
			return nil, &AdapterError{
				Code:       eb.Error.Code,
				Step:       eb.Error.Step,
				RemoteCode: eb.Error.RemoteCode,
				Uncertain:  eb.Error.Uncertain || write && eb.Error.Code == "REQUEST_TIMEOUT",
			}
		}
		return nil, &AdapterError{
			Code:       fmt.Sprintf("LOOM_LINK_HTTP_%d", resp.StatusCode),
			RemoteCode: resp.Status,
			Uncertain:  write,
		}
	}
	return raw, nil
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

type linkFileItem struct {
	FID      string `json:"fid"`
	CID      string `json:"cid"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Pickcode string `json:"pickcode"`
	IsDir    bool   `json:"is_dir"`
	SHA1     string `json:"sha1"`
	ModTime  int64  `json:"mod_time,omitempty"`
}

type linkFilesResponse struct {
	OK          bool           `json:"ok"`
	Files       []linkFileItem `json:"files"`
	NextOffset  *int           `json:"next_offset"`
	Breadcrumbs []PathSegment  `json:"breadcrumbs"`
}

func (c *Cloud115Backend) listDir(ctx context.Context, dirRef storage.BackendRef, priority string) ([]Entry, []PathSegment, error) {
	cid := normalizeCID(dirRef)
	var out []Entry
	var breadcrumbs []PathSegment
	offset := 0
	for range 50 {
		q := url.Values{
			"cid":      {cid},
			"offset":   {fmt.Sprintf("%d", offset)},
			"priority": {priority},
		}
		raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/link/p115/files", q, nil, false, 30*time.Second)
		if err != nil {
			return nil, nil, err
		}
		var page linkFilesResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, nil, &AdapterError{Code: "INVALID_FILE_LIST"}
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

// ListDirWithBreadcrumbs lists a 115 directory at interactive priority (UI browsing).
func (c *Cloud115Backend) ListDirWithBreadcrumbs(ctx context.Context, dirRef storage.BackendRef) ([]Entry, []PathSegment, error) {
	return c.listDir(ctx, dirRef, linkP115PriorityInteractive)
}

func (c *Cloud115Backend) ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error) {
	entries, _, err := c.listDir(ctx, dirRef, linkP115PriorityTask)
	return entries, err
}

// Stat checks the parent directory cache before issuing a listing call.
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
		raw, err := c.doJSON(ctx, http.MethodPost, "/api/v1/link/p115/ensure-folder", nil, map[string]any{
			"parent_cid": cur,
			"name":       seg,
			"priority":   linkP115PriorityTask,
		}, true, 120*time.Second)
		if err != nil {
			return storage.BackendRef{}, err
		}
		var resp struct {
			OK  bool   `json:"ok"`
			CID string `json:"cid"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || resp.CID == "" {
			return storage.BackendRef{}, &AdapterError{Code: "LOOM_LINK_BAD_RESPONSE", Uncertain: true}
		}
		c.InvalidateDirCache(parentBefore)
		cur = resp.CID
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
		if _, err := c.doJSON(ctx, http.MethodPost, "/api/v1/link/p115/move", nil, map[string]any{
			"source_cid": src.ParentCID,
			"fids":       []string{src.FID},
			"target_cid": dstCID,
			"priority":   linkP115PriorityTask,
		}, true, 60*time.Second); err != nil {
			return OpResult{}, err
		}
	}
	if dstName != "" {
		if _, err := c.doJSON(ctx, http.MethodPost, "/api/v1/link/p115/rename", nil, map[string]any{
			"source_cid": dstCID,
			"renames":    map[string]string{src.FID: dstName},
			"priority":   linkP115PriorityTask,
		}, true, 60*time.Second); err != nil {
			return OpResult{}, err
		}
	}
	c.InvalidateDirCache(src.ParentCID, dstCID)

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
	q := url.Values{
		"cid":      {ref.FID},
		"offset":   {"0"},
		"priority": {linkP115PriorityBackground},
	}
	raw, err := c.doJSON(ctx, http.MethodGet, "/api/v1/link/p115/files", q, nil, false, 30*time.Second)
	if err != nil {
		return err
	}
	var page linkFilesResponse
	if err := json.Unmarshal(raw, &page); err != nil {
		return &AdapterError{Code: "INVALID_FILE_LIST"}
	}
	if len(page.Files) > 0 {
		return errors.New("DIR_NOT_EMPTY")
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/v1/link/p115/delete", nil, map[string]any{
		"source_cid": ref.ParentCID,
		"fids":       []string{ref.FID},
		"priority":   linkP115PriorityBackground,
	}, true, 60*time.Second); err != nil {
		return err
	}
	c.InvalidateDirCache(ref.ParentCID, ref.FID)
	return nil
}

func (c *Cloud115Backend) Purge(ctx context.Context, ref storage.BackendRef) error {
	if ref.FID == "" {
		return errors.New("P115_FID_REQUIRED")
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/api/v1/link/p115/delete", nil, map[string]any{
		"source_cid": ref.ParentCID,
		"fids":       []string{ref.FID},
		"priority":   linkP115PriorityTask,
	}, true, 60*time.Second); err != nil {
		return err
	}
	c.InvalidateDirCache(ref.ParentCID, ref.FID)
	return nil
}

func (c *Cloud115Backend) ComputeSHA1(_ context.Context, ref storage.BackendRef) (string, error) {
	return "", fmt.Errorf("p115 SHA1 is provided by directory listing (fid=%s)", ref.FID)
}
