package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
)

// JournalRef describes a backend object reference inside a journal record.
type JournalRef struct {
	Ref    string `json:"ref,omitempty"`
	Parent string `json:"parent,omitempty"`
	Name   string `json:"name,omitempty"`
}

// JournalPre captures the verified precondition snapshot before execution.
type JournalPre struct {
	Size   int64  `json:"size,omitempty"`
	SHA1   string `json:"sha1,omitempty"`
	Mtime  string `json:"mtime,omitempty"`
	Exists bool   `json:"exists,omitempty"`
}

// JournalErr captures a sanitized error on failure.
type JournalErr struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Uncertain bool   `json:"uncertain,omitempty"` // write may have been applied remotely despite the error
}

// JournalEntry follows §6.5.3 Append-Only JSONL format.
type JournalEntry struct {
	V          int         `json:"v"`
	Run        string      `json:"run"`
	Seq        int         `json:"seq"`
	Phase      string      `json:"phase"` // intent | applied | failed | skipped | reverted
	TS         string      `json:"ts"`
	Op         string      `json:"op"`
	Backend    string      `json:"backend"`
	Src        JournalRef  `json:"src"`
	Dst        JournalRef  `json:"dst"`
	Pre        JournalPre  `json:"pre"`
	Actual     *JournalRef `json:"actual,omitempty"`
	Reversible bool        `json:"reversible"`
	Err        *JournalErr `json:"err"`
}

// JournalPath returns the canonical JSONL path for a run.
func (s *Store) JournalPath(runID string) string {
	return filepath.Join(s.dataDir, "journal", runID+".jsonl")
}

// AppendJournal writes an entry to journal/<run_id>.jsonl with fsync (WAL) and mirrors it into SQLite.
func (s *Store) AppendJournal(entry JournalEntry) error {
	if entry.V == 0 {
		entry.V = 1
	}
	if entry.TS == "" {
		entry.TS = id.NowUTC()
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	jPath := s.JournalPath(entry.Run)
	if err := os.MkdirAll(filepath.Dir(jPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(jPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open journal: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("write journal: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("fsync journal: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}

	revInt := 0
	if entry.Reversible {
		revInt = 1
	}
	_, err = s.writeDB.Exec(
		`INSERT INTO journal_entries(run_id, seq, phase, ts, op, backend, entry_js, reversible)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.Run, entry.Seq, entry.Phase, entry.TS, entry.Op, entry.Backend, string(line), revInt,
	)
	return err
}

// ReadJournal reads all journal entries for a run, preferring the append-only JSONL file as source of truth.
func (s *Store) ReadJournal(runID string) ([]JournalEntry, error) {
	jPath := s.JournalPath(runID)
	f, err := os.Open(jPath)
	if err == nil {
		defer f.Close()
		var out []JournalEntry
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for sc.Scan() {
			txt := strings.TrimSpace(sc.Text())
			if txt == "" {
				continue
			}
			var e JournalEntry
			if err := json.Unmarshal([]byte(txt), &e); err == nil {
				out = append(out, e)
			}
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return out, nil
	}

	// Fallback to SQLite mirror if JSONL not found.
	rows, err := s.readDB.Query(`SELECT entry_js FROM journal_entries WHERE run_id = ? ORDER BY rowid ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JournalEntry
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e JournalEntry
		if err := json.Unmarshal([]byte(raw), &e); err == nil {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// LatestJournalBySeq collapses an append-only journal stream into the final state per seq.
func LatestJournalBySeq(entries []JournalEntry) []JournalEntry {
	bySeq := make(map[int]JournalEntry, len(entries))
	seqs := make([]int, 0, len(entries))
	for _, e := range entries {
		if _, ok := bySeq[e.Seq]; !ok {
			seqs = append(seqs, e.Seq)
		}
		bySeq[e.Seq] = e
	}
	sort.Ints(seqs)
	out := make([]JournalEntry, 0, len(seqs))
	for _, seq := range seqs {
		out = append(out, bySeq[seq])
	}
	return out
}

// PruneOldJournals enforces S-RB-06: retain at least 30 runs OR 90 days (whichever is longer).
func (s *Store) PruneOldJournals(minKeepRuns int, minKeepDays int) (int, error) {
	if minKeepRuns < 30 {
		minKeepRuns = 30
	}
	if minKeepDays < 90 {
		minKeepDays = 90
	}
	runs, err := s.ListRuns(500)
	if err != nil || len(runs) <= minKeepRuns {
		return 0, err
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -minKeepDays)
	pruned := 0
	for i := minKeepRuns; i < len(runs); i++ {
		r := runs[i]
		ts, err := time.Parse(time.RFC3339Nano, r.StartedAt)
		if err != nil || !ts.Before(cutoff) {
			continue
		}
		_ = os.Remove(s.JournalPath(r.ID))
		s.writeMu.Lock()
		_, _ = s.writeDB.Exec(`DELETE FROM journal_entries WHERE run_id = ?`, r.ID)
		_, _ = s.writeDB.Exec(`DELETE FROM runs WHERE id = ?`, r.ID)
		s.writeMu.Unlock()
		pruned++
	}
	return pruned, nil
}
