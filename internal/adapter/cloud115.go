package adapter

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/p115"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// Cloud115Backend adapts p115.Client + p115.Gateway into the unified Backend interface.
type Cloud115Backend struct {
	Client  *p115.Client
	Gateway *p115.Gateway
}

// NewCloud115Backend creates a 115 backend adapter.
func NewCloud115Backend(client *p115.Client, gw *p115.Gateway) *Cloud115Backend {
	return &Cloud115Backend{Client: client, Gateway: gw}
}

func (c *Cloud115Backend) Kind() string { return "p115" }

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

func (c *Cloud115Backend) ListDir(ctx context.Context, dirRef storage.BackendRef) ([]Entry, error) {
	cid := strings.TrimSpace(dirRef.FID)
	if cid == "" {
		cid = strings.TrimPrefix(strings.TrimSpace(dirRef.Path), "cid:")
	}
	if cid == "" {
		cid = "0"
	}
	var out []Entry
	offset := 0
	for range 50 {
		var page p115.FilePage
		err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			var e error
			page, e = c.Client.Files(ctx, cid, offset)
			return e
		})
		if err != nil {
			return nil, err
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
	return out, nil
}

func (c *Cloud115Backend) Stat(ctx context.Context, ref storage.BackendRef) (Entry, bool, error) {
	parentCID := strings.TrimSpace(ref.ParentCID)
	if parentCID == "" {
		return Entry{}, false, errors.New("P115_PARENT_CID_REQUIRED")
	}
	entries, err := c.ListDir(ctx, storage.BackendRef{FID: parentCID})
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range entries {
		if ref.FID != "" && e.BackendRef.FID == ref.FID {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

func (c *Cloud115Backend) EnsureDir(ctx context.Context, rootRef storage.BackendRef, relPath string) (storage.BackendRef, error) {
	cur := strings.TrimSpace(rootRef.FID)
	if cur == "" {
		cur = strings.TrimPrefix(strings.TrimSpace(rootRef.Path), "cid:")
	}
	if cur == "" {
		cur = "0"
	}
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"))
	if clean == "." || clean == "/" || clean == "" {
		return storage.BackendRef{FID: cur}, nil
	}
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return storage.BackendRef{}, errors.New("INVALID_RELATIVE_PATH")
		}
		var nextCID string
		err := c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
			var e error
			nextCID, e = c.Client.EnsureFolder(ctx, cur, seg)
			return e
		})
		if err != nil {
			return storage.BackendRef{}, err
		}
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
	// Probe with P2 priority before deleting to ensure directory is genuinely empty (S-SAF-12).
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
	return c.run(ctx, p115.P2Background, func(ctx context.Context) error {
		return c.Client.BatchDelete(ctx, ref.ParentCID, []string{ref.FID})
	})
}

func (c *Cloud115Backend) Purge(ctx context.Context, ref storage.BackendRef) error {
	if ref.FID == "" {
		return errors.New("P115_FID_REQUIRED")
	}
	return c.run(ctx, p115.P1ActiveTask, func(ctx context.Context) error {
		return c.Client.BatchDelete(ctx, ref.ParentCID, []string{ref.FID})
	})
}

func (c *Cloud115Backend) ComputeSHA1(_ context.Context, ref storage.BackendRef) (string, error) {
	return "", fmt.Errorf("p115 SHA1 is provided by directory listing (fid=%s)", ref.FID)
}
