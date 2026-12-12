package loombridge

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestBridgeReadOnlySync(t *testing.T) {
	dir := t.TempDir()

	dbPath := filepath.Join(dir, "loom.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE kv_settings (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			source_uri TEXT NOT NULL DEFAULT '',
			identity TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			stage TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			target_cid TEXT NOT NULL DEFAULT '0',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	setKV := func(k string, v any) {
		b, _ := json.Marshal(v)
		if _, err := db.Exec(`INSERT INTO kv_settings(key, value_json, updated_at) VALUES(?, ?, ?)`, k, string(b), time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
	}

	setKV("p115_config", map[string]any{
		"cloud_root_cid":  "1001",
		"cloud_root_name": "媒体库",
		"offline_cid":     "1002",
		"offline_name":    "离线下载",
	})
	setKV("unpack_config", map[string]any{
		"extract_output_cid":   "2001",
		"extract_output_name":  "解压输出",
		"original_archive_cid": "2002",
	})
	setKV("local_paths_config", map[string]any{
		"media_root":     "/media",
		"work_dir":       "/work",
		"extract_output": "/media/unpack",
	})
	setKV("p115_circuit_state", map[string]any{
		"until_unix": time.Now().Add(10 * time.Minute).Unix(),
		"code":       "RATE_LIMIT_990001",
	})

	now := time.Now().Unix()
	_, _ = db.Exec(`INSERT INTO tasks(kind, title, status, stage, detail, target_cid, created_at, updated_at) VALUES
		('magnet', 'active-dl', 'running', 'offline_poll', 'downloading', '3001', ?, ?),
		('extract', 'done-pack', 'done', 'done', 'ok', '2001', ?, ?)`, now, now, now-10, now-5)

	changedCalls := 0
	br := New(dir, func(prev, cur State) { changedCalls++ })
	st := br.SyncNow(context.Background())

	if !st.Available {
		t.Fatalf("expected Available=true, err=%s", st.Error)
	}
	if st.CloudRootCID != "1001" || st.ExtractOutputCID != "2001" || st.OriginalArchiveCID != "2002" {
		t.Fatalf("unexpected CIDs: %+v", st)
	}
	if st.LocalExtractOutput != "/media/unpack" {
		t.Fatalf("unexpected local paths: %+v", st)
	}
	if !st.CircuitOpen || st.CircuitCode != "RATE_LIMIT_990001" {
		t.Fatalf("expected circuit open, got %+v", st)
	}
	if len(st.ActiveLockedCIDs) != 1 || st.ActiveLockedCIDs[0] != "3001" {
		t.Fatalf("unexpected active locked cids: %+v", st.ActiveLockedCIDs)
	}
	if len(st.RecentCompleted) != 1 || st.RecentCompleted[0].Title != "done-pack" {
		t.Fatalf("unexpected recent completed: %+v", st.RecentCompleted)
	}
	if changedCalls != 1 {
		t.Fatalf("expected onChange called once, got %d", changedCalls)
	}

	// SyncIfChanged without modification should be a no-op
	if _, reloaded := br.SyncIfChanged(context.Background()); reloaded {
		t.Fatalf("expected no reload when files unchanged")
	}
}

func TestBridgeDefaultLocalRoots(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "loom.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`
		CREATE TABLE kv_settings (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, updated_at INTEGER NOT NULL);
		CREATE TABLE tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			source_uri TEXT NOT NULL DEFAULT '',
			identity TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			stage TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			target_cid TEXT NOT NULL DEFAULT '0',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
	`); err != nil {
		t.Fatal(err)
	}

	// Before Loom's path center has saved anything, the bridge must expose the
	// image defaults so Sorter resolves the same /loom tree as Loom.
	st := New(dir, nil).SyncNow(context.Background())
	if !st.Available {
		t.Fatalf("expected Available=true, err=%s", st.Error)
	}
	if st.LocalMediaRoot != "/loom" || st.LocalWorkDir != "/loom/.loom-work" {
		t.Fatalf("unexpected default local roots: media=%q work=%q", st.LocalMediaRoot, st.LocalWorkDir)
	}
}

func TestExtractDetailOutputRefSeparators(t *testing.T) {
	cases := []struct {
		name, detail, want string
	}{
		{"alias only", "本地 7z 解压完成，输出：media:/解压输出/2026-01-01/pkg", "media:/解压输出/2026-01-01/pkg"},
		{"handoff suffix", "NAS 本地 7zz 解压完成，输出：media:/解压输出/pkg · 交接清单：01ABC", "media:/解压输出/pkg"},
		{"original deleted note", "NAS 本地 7zz 解压完成（共 3 个文件），输出：media:/解压输出/pkg；已删除本地原包（3 个文件） · 交接清单：01ABC", "media:/解压输出/pkg"},
		{"original archived note", "NAS 本地 7zz 解压完成，输出：work:/out/pkg；原包已移入原包留存（2 个文件）", "work:/out/pkg"},
		{"comma and parens in name", "输出：media:/解压输出/合集（2024），上集/pkg", "media:/解压输出/合集（2024），上集/pkg"},
		{"trailing period", "输出：media:/解压输出/pkg。", "media:/解压输出/pkg"},
		{"no marker", "解压完成", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractDetailOutputRef(tc.detail); got != tc.want {
				t.Fatalf("extractDetailOutputRef(%q) = %q, want %q", tc.detail, got, tc.want)
			}
		})
	}
}
