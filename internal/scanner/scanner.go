package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/adapter"
	"github.com/zaiwuli/loom-sorter/internal/analyzer"
	"github.com/zaiwuli/loom-sorter/internal/events"
	"github.com/zaiwuli/loom-sorter/internal/id"
	"github.com/zaiwuli/loom-sorter/internal/rules"
	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const maxLocalHashBytesPerPass int64 = 1 << 30

// PassMetrics summarizes timing, hashing volume, cache hits, and truncation for
// a single scan pass.
type PassMetrics struct {
	Elapsed        time.Duration `json:"-"`
	ElapsedMs      int64         `json:"elapsed_ms"`
	HashElapsed    time.Duration `json:"-"`
	HashElapsedMs  int64         `json:"hash_elapsed_ms"`
	HashedFiles    int           `json:"hashed_files"`
	HashedBytes    int64         `json:"hashed_bytes"`
	HashCacheHits  int           `json:"hash_cache_hits"`
	TruncateReason string        `json:"truncate_reason,omitempty"`
}

// ScannerStats aggregates scan pass metrics and budget trigger counts.
type ScannerStats struct {
	Passes             int            `json:"passes"`
	TotalHashElapsedMs int64          `json:"total_hash_elapsed_ms"`
	TotalHashedFiles   int            `json:"total_hashed_files"`
	TotalHashedBytes   int64          `json:"total_hashed_bytes"`
	TotalHashCacheHits int            `json:"total_hash_cache_hits"`
	BudgetHits         map[string]int `json:"budget_hits,omitempty"`
	LastPass           PassMetrics    `json:"last_pass"`
}

type sha1CacheLookup interface {
	LookupCachedSHA1(ref storage.BackendRef) (string, bool)
}

// Scanner performs resumable, budget-controlled read-only directory traversal producing immutable Snapshots.
type Scanner struct {
	Store *storage.Store
	Bus   *events.Bus

	metricsMu sync.RWMutex
	stats     ScannerStats
}

// Stats returns a snapshot of cumulative scan/hash metrics and budget triggers.
func (sc *Scanner) Stats() ScannerStats {
	sc.metricsMu.RLock()
	defer sc.metricsMu.RUnlock()
	out := sc.stats
	if len(sc.stats.BudgetHits) > 0 {
		out.BudgetHits = make(map[string]int, len(sc.stats.BudgetHits))
		for k, v := range sc.stats.BudgetHits {
			out.BudgetHits[k] = v
		}
	}
	return out
}

func (sc *Scanner) recordPassMetrics(m PassMetrics) {
	sc.metricsMu.Lock()
	sc.stats.Passes++
	sc.stats.TotalHashElapsedMs += m.HashElapsedMs
	sc.stats.TotalHashedFiles += m.HashedFiles
	sc.stats.TotalHashedBytes += m.HashedBytes
	sc.stats.TotalHashCacheHits += m.HashCacheHits
	if m.TruncateReason != "" {
		if sc.stats.BudgetHits == nil {
			sc.stats.BudgetHits = make(map[string]int)
		}
		sc.stats.BudgetHits[m.TruncateReason]++
	}
	sc.stats.LastPass = m
	sc.metricsMu.Unlock()
}

// StartOptions configures a new ScanJob.
type StartOptions struct {
	SourceID          string
	RootRef           string
	TimeBudgetSec     int
	MaxDirs           int
	MaxItems          int
	MaxLocalHashBytes int64
	ComputeLocalSHA   bool
	LockedDirRefs     map[string]bool
}

// RunScan starts a new ScanJob (or resumes an existing truncated job if resumeJobID != "") and returns both ScanJob and Snapshot.
func (sc *Scanner) RunScan(ctx context.Context, be adapter.Backend, rs *rules.RuleSet, opts StartOptions, resumeJobID string) (storage.ScanJob, storage.Snapshot, error) {
	return sc.runScan(ctx, be, rs, opts, resumeJobID, true)
}

// ScanInMemory scans a directory purely in memory without persisting scan_jobs or snapshots to SQLite.
func (sc *Scanner) ScanInMemory(ctx context.Context, be adapter.Backend, rs *rules.RuleSet, opts StartOptions) (storage.ScanJob, storage.Snapshot, error) {
	return sc.runScan(ctx, be, rs, opts, "", false)
}

func (sc *Scanner) runScan(ctx context.Context, be adapter.Backend, rs *rules.RuleSet, opts StartOptions, resumeJobID string, persist bool) (storage.ScanJob, storage.Snapshot, error) {
	now := id.NowUTC()
	var job storage.ScanJob
	var existingItems []storage.SnapshotItem
	var existingDirs []storage.DirNode

	if resumeJobID != "" {
		found, ok, err := sc.Store.GetScanJob(resumeJobID)
		if err != nil {
			return job, storage.Snapshot{}, err
		}
		if !ok {
			return job, storage.Snapshot{}, fmt.Errorf("SCAN_JOB_NOT_FOUND: %s", resumeJobID)
		}
		job = found
		if job.SnapshotID != "" {
			if prevSnap, ok, _ := sc.Store.GetSnapshot(job.SnapshotID, true); ok {
				existingItems = prevSnap.Items
				existingDirs = prevSnap.DirNodes
			}
		}
		job.Status = "running"
		job.Truncated = false
		job.TruncateReason = ""
		job.ErrorMsg = ""
		job.UpdatedAt = now
		// Resume callers may raise budgets to push past a previous truncation
		// (in particular MAX_ITEMS_REACHED, where len(items) already equals the
		// old cap and the pass would otherwise truncate immediately forever).
		if opts.MaxItems > job.MaxItems {
			job.MaxItems = opts.MaxItems
		}
		if opts.MaxDirs > job.MaxDirs {
			job.MaxDirs = opts.MaxDirs
		}
		if opts.TimeBudgetSec > job.TimeBudgetSec {
			job.TimeBudgetSec = opts.TimeBudgetSec
		}
	} else {
		if opts.TimeBudgetSec <= 0 {
			opts.TimeBudgetSec = 45
		}
		if opts.MaxDirs <= 0 {
			opts.MaxDirs = 80
		}
		if opts.MaxItems <= 0 {
			opts.MaxItems = 1500
		}
		job = storage.ScanJob{
			ID:            id.NewULID(),
			SourceID:      opts.SourceID,
			Backend:       be.Kind(),
			RootRef:       opts.RootRef,
			Status:        "running",
			TimeBudgetSec: opts.TimeBudgetSec,
			MaxDirs:       opts.MaxDirs,
			MaxItems:      opts.MaxItems,
			Cursor: storage.ScanCursor{
				Queue: []storage.ScanQueueEntry{{
					Ref:     opts.RootRef,
					RelPath: "",
					Depth:   0,
					Name:    path.Base(strings.ReplaceAll(opts.RootRef, "\\", "/")),
				}},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
	}

	if persist && sc.Store != nil {
		if err := sc.Store.SaveScanJob(job); err != nil {
			return job, storage.Snapshot{}, err
		}
		sc.publish("scan.started", job)
	}

	passStarted := time.Now()
	initialCursor := cloneScanCursor(job.Cursor)
	deadline := passStarted.Add(time.Duration(job.TimeBudgetSec) * time.Second)
	hashBudget := opts.MaxLocalHashBytes
	if hashBudget <= 0 {
		hashBudget = maxLocalHashBytesPerPass
	}
	hashedBytes := int64(0)
	hashedFiles := 0
	hashCacheHits := 0
	var hashElapsed time.Duration
	cacheLookup, _ := be.(sha1CacheLookup)
	items := existingItems
	dirNodes := existingDirs
	snapID := id.NewULID()

	protectedNames := map[string]bool{}
	if rs != nil {
		for _, p := range rs.ProtectedDirs {
			protectedNames[strings.ToLower(strings.TrimSpace(p))] = true
		}
	}

	for len(job.Cursor.Queue) > 0 {
		if err := ctx.Err(); err != nil {
			job.Cursor = cloneScanCursor(initialCursor)
			job.Status = "failed"
			job.ErrorMsg = err.Error()
			job.UpdatedAt = id.NowUTC()
			if persist && sc.Store != nil {
				_ = sc.Store.SaveScanJob(job)
			}
			return job, storage.Snapshot{}, err
		}
		if time.Now().After(deadline) {
			job.Truncated = true
			job.TruncateReason = "TIME_BUDGET_REACHED"
			break
		}
		if job.Cursor.DirsVisited >= job.MaxDirs {
			job.Truncated = true
			job.TruncateReason = "MAX_DIRS_REACHED"
			break
		}
		if len(items) >= job.MaxItems {
			job.Truncated = true
			job.TruncateReason = "MAX_ITEMS_REACHED"
			break
		}

		cur := job.Cursor.Queue[0]

		var listRef storage.BackendRef
		if be.Kind() == "local" || be.Kind() == "cd2" {
			listRef = storage.BackendRef{Path: cur.Ref}
		} else {
			listRef = storage.BackendRef{FID: strings.TrimPrefix(cur.Ref, "cid:")}
		}

		listCtx, cancelList := context.WithDeadline(ctx, deadline)
		entries, err := be.ListDir(listCtx, listRef)
		cancelList()
		job.Cursor.Requests++
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				job.Truncated = true
				job.TruncateReason = "TIME_BUDGET_REACHED"
				break
			}
			// Do not commit in-memory progress on an unsuccessful pass. Restoring the
			// pass-start cursor keeps the saved snapshot and resume position aligned.
			job.Status = "failed"
			job.Cursor = cloneScanCursor(initialCursor)
			job.ErrorMsg = err.Error()
			job.UpdatedAt = id.NowUTC()
			if persist && sc.Store != nil {
				_ = sc.Store.SaveScanJob(job)
				sc.publish("scan.failed", job)
			}
			return job, storage.Snapshot{}, err
		}
		// The directory stays at the queue head until fully consumed. If the
		// item cap hits mid-listing, record the next unconsumed entry index in
		// Offset and stop; a resume re-lists the directory and skips the
		// already-consumed prefix instead of losing the tail (previously the
		// head was popped first and the tail was silently dropped, after
		// which the snapshot could wrongly report Complete=true).
		includeHidden := rs != nil && rs.Defaults.IncludeHidden
		partialDir := false
		for idx, e := range entries {
			if idx < cur.Offset {
				continue
			}
			if ctx.Err() != nil {
				job.Cursor = cloneScanCursor(initialCursor)
				job.Status = "failed"
				job.ErrorMsg = ctx.Err().Error()
				job.UpdatedAt = id.NowUTC()
				if persist && sc.Store != nil {
					_ = sc.Store.SaveScanJob(job)
				}
				return job, storage.Snapshot{}, ctx.Err()
			}
			if time.Now().After(deadline) {
				job.Truncated = true
				job.TruncateReason = "TIME_BUDGET_REACHED"
				cur.Offset = idx
				job.Cursor.Queue[0] = cur
				partialDir = true
				break
			}
			if len(items) >= job.MaxItems {
				job.Truncated = true
				job.TruncateReason = "MAX_ITEMS_REACHED"
				cur.Offset = idx
				job.Cursor.Queue[0] = cur
				partialDir = true
				break
			}
			rel := e.Name
			if cur.RelPath != "" {
				rel = cur.RelPath + "/" + e.Name
			}
			itemID := id.NewULID()
			_, ext := rules.SafeFileExt(e.Name, e.Kind == "dir")
			mt := ""
			if e.Kind == "dir" {
				mt = "dir"
			} else if rs != nil {
				mt = rs.MediaTypeForExt(ext)
			}
			sha := strings.ToUpper(e.SHA1)
			shouldHash := sha == "" && e.Kind == "file" && be.Kind() == "local" && opts.ComputeLocalSHA && e.Size > 0 && e.Size <= 256*1024*1024 && e.Size <= hashBudget
			if shouldHash && cacheLookup != nil {
				if cachedSHA, hit := cacheLookup.LookupCachedSHA1(e.BackendRef); hit {
					sha = cachedSHA
					hashCacheHits++
					shouldHash = false
				}
			}
			if shouldHash && e.Size > hashBudget-hashedBytes {
				job.Truncated = true
				job.TruncateReason = "HASH_BUDGET_REACHED"
				cur.Offset = idx
				job.Cursor.Queue[0] = cur
				partialDir = true
				break
			}
			if shouldHash {
				hashedBytes += e.Size
				hashedFiles++
				hashStarted := time.Now()
				hashCtx, cancelHash := context.WithDeadline(ctx, deadline)
				sum, hashErr := be.ComputeSHA1(hashCtx, e.BackendRef)
				cancelHash()
				hashElapsed += time.Since(hashStarted)
				if hashErr == nil {
					sha = sum
				}
			}

			flags := storage.ItemFlags{
				Hidden:    strings.HasPrefix(e.Name, "."),
				System:    analyzer.IsHardExcluded(e.Name, true),
				Temp:      e.Kind == "file" && analyzer.IsInProgressDownload(e.Name),
				Protected: e.Kind == "dir" && protectedNames[strings.ToLower(e.Name)],
				Locked:    opts.LockedDirRefs[e.BackendRef.FID] || opts.LockedDirRefs[e.BackendRef.Path],
			}
			si := storage.SnapshotItem{
				SnapshotID:   snapID,
				ItemID:       itemID,
				StableKey:    e.StableKey,
				BackendRef:   e.BackendRef,
				ParentItemID: cur.ParentItemID,
				Name:         e.Name,
				RelPath:      rel,
				Kind:         e.Kind,
				Size:         e.Size,
				Mtime:        e.Mtime,
				SHA1:         sha,
				Ext:          strings.ToLower(ext),
				MediaType:    mt,
				Depth:        cur.Depth + 1,
				Flags:        flags,
			}
			items = append(items, si)
			job.Cursor.Scanned = len(items)

			if e.Kind == "dir" && !analyzer.IsHardExcluded(e.Name, includeHidden) && !flags.Locked {
				nextRef := e.BackendRef.Path
				if be.Kind() == "p115" {
					nextRef = e.BackendRef.FID
				}
				dirNodes = append(dirNodes, storage.DirNode{
					ItemID:       itemID,
					ParentItemID: cur.ParentItemID,
					Ref:          nextRef,
					Name:         e.Name,
					RelPath:      rel,
					Depth:        cur.Depth + 1,
					Protected:    flags.Protected,
					Locked:       flags.Locked,
				})
				maxDepth := 6
				if rs != nil && rs.Defaults.MaxDepth > 0 {
					maxDepth = rs.Defaults.MaxDepth
				}
				if cur.Depth+1 <= maxDepth+2 {
					job.Cursor.Queue = append(job.Cursor.Queue, storage.ScanQueueEntry{
						Ref:          nextRef,
						RelPath:      rel,
						ParentItemID: itemID,
						Depth:        cur.Depth + 1,
						Name:         e.Name,
					})
				}
			}
		}
		if partialDir {
			break
		}
		if err := ctx.Err(); err != nil {
			job.Cursor = cloneScanCursor(initialCursor)
			job.Status = "failed"
			job.ErrorMsg = err.Error()
			job.UpdatedAt = id.NowUTC()
			if persist && sc.Store != nil {
				_ = sc.Store.SaveScanJob(job)
			}
			return job, storage.Snapshot{}, err
		}
		job.Cursor.Queue = job.Cursor.Queue[1:]
		job.Cursor.DirsVisited++
	}

	// Stamp new snapshotID on all items (including resumed ones)
	for i := range items {
		items[i].SnapshotID = snapID
	}

	complete := !job.Truncated && len(job.Cursor.Queue) == 0
	hashPayload, _ := json.Marshal(items)
	snap := storage.Snapshot{
		ID:          snapID,
		ScanJobID:   job.ID,
		Backend:     be.Kind(),
		RootRef:     job.RootRef,
		ItemCount:   len(items),
		Complete:    complete,
		ContentHash: id.SHA256Hex(hashPayload),
		DirNodes:    dirNodes,
		Items:       items,
		CreatedAt:   id.NowUTC(),
	}
	if complete {
		job.Status = "completed"
	} else {
		job.Status = "truncated"
	}
	job.SnapshotID = snap.ID
	job.UpdatedAt = id.NowUTC()
	passElapsed := time.Since(passStarted)
	passMetrics := PassMetrics{
		Elapsed:        passElapsed,
		ElapsedMs:      passElapsed.Milliseconds(),
		HashElapsed:    hashElapsed,
		HashElapsedMs:  hashElapsed.Milliseconds(),
		HashedFiles:    hashedFiles,
		HashedBytes:    hashedBytes,
		HashCacheHits:  hashCacheHits,
		TruncateReason: job.TruncateReason,
	}
	sc.recordPassMetrics(passMetrics)

	if persist && sc.Store != nil {
		if err := sc.Store.SaveSnapshot(snap); err != nil {
			return job, snap, err
		}
		if err := sc.Store.SaveScanJob(job); err != nil {
			return job, snap, err
		}
		if job.Truncated || passMetrics.HashElapsed >= 500*time.Millisecond {
			sc.Store.AppendLog("info", "scanner", fmt.Sprintf(
				"扫描轮次结束（job=%s，状态=%s，原因=%s，耗时=%dms，哈希耗时=%dms，哈希文件=%d，哈希字节=%d，缓存命中=%d）",
				job.ID, job.Status, job.TruncateReason, passMetrics.ElapsedMs, passMetrics.HashElapsedMs,
				passMetrics.HashedFiles, passMetrics.HashedBytes, passMetrics.HashCacheHits,
			))
		}
		sc.publish("scan.finished", map[string]any{
			"job":         job,
			"snapshot_id": snap.ID,
			"item_count":  snap.ItemCount,
			"metrics":     passMetrics,
		})
	}
	return job, snap, nil
}

func cloneScanCursor(cursor storage.ScanCursor) storage.ScanCursor {
	cursor.Queue = append([]storage.ScanQueueEntry(nil), cursor.Queue...)
	return cursor
}

func (sc *Scanner) publish(ev string, payload any) {
	if sc.Bus != nil {
		sc.Bus.Publish(ev, payload)
	}
}
