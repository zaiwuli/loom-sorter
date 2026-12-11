package storage

import (
	"fmt"

	"github.com/zaiwuli/loom-sorter/internal/id"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial_structured_schema",
		sql: `
CREATE TABLE IF NOT EXISTS kv_settings (
	key        TEXT PRIMARY KEY,
	value      TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_tokens (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	token_hash TEXT NOT NULL UNIQUE,
	scope      TEXT NOT NULL DEFAULT 'all',
	created_at TEXT NOT NULL,
	last_used  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sources (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL, -- handoff | manual | schedule
	backend    TEXT NOT NULL, -- local | p115
	root_ref   TEXT NOT NULL,
	cron_expr  TEXT NOT NULL DEFAULT '',
	policy     TEXT NOT NULL DEFAULT 'plan_only', -- plan_only | auto_safe_only
	include_js TEXT NOT NULL DEFAULT '[]',
	exclude_js TEXT NOT NULL DEFAULT '[]',
	enabled    INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS scan_jobs (
	id              TEXT PRIMARY KEY,
	source_id       TEXT NOT NULL DEFAULT '',
	backend         TEXT NOT NULL,
	root_ref        TEXT NOT NULL,
	status          TEXT NOT NULL, -- running | completed | truncated | failed
	cursor_js       TEXT NOT NULL DEFAULT '{}',
	time_budget_sec INTEGER NOT NULL DEFAULT 45,
	max_dirs        INTEGER NOT NULL DEFAULT 80,
	max_items       INTEGER NOT NULL DEFAULT 1500,
	truncated       INTEGER NOT NULL DEFAULT 0,
	truncate_reason TEXT NOT NULL DEFAULT '',
	stats_js        TEXT NOT NULL DEFAULT '{}',
	snapshot_id     TEXT NOT NULL DEFAULT '',
	error_msg       TEXT NOT NULL DEFAULT '',
	created_at      TEXT NOT NULL,
	updated_at      TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS snapshots (
	id           TEXT PRIMARY KEY,
	scan_job_id  TEXT NOT NULL DEFAULT '',
	backend      TEXT NOT NULL,
	root_ref     TEXT NOT NULL,
	item_count   INTEGER NOT NULL DEFAULT 0,
	complete     INTEGER NOT NULL DEFAULT 1,
	content_hash TEXT NOT NULL,
	dir_nodes_js TEXT NOT NULL DEFAULT '[]',
	created_at   TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS snapshot_items (
	snapshot_id    TEXT NOT NULL,
	item_id        TEXT NOT NULL,
	stable_key     TEXT NOT NULL,
	backend_ref_js TEXT NOT NULL,
	parent_item_id TEXT NOT NULL DEFAULT '',
	name           TEXT NOT NULL,
	rel_path       TEXT NOT NULL,
	kind           TEXT NOT NULL, -- file | dir
	size           INTEGER NOT NULL DEFAULT 0,
	mtime          TEXT NOT NULL DEFAULT '',
	sha1           TEXT NOT NULL DEFAULT '',
	ext            TEXT NOT NULL DEFAULT '',
	media_type     TEXT NOT NULL DEFAULT '',
	depth          INTEGER NOT NULL DEFAULT 0,
	flags_js       TEXT NOT NULL DEFAULT '{}',
	PRIMARY KEY (snapshot_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_snapshot_items_snap ON snapshot_items(snapshot_id);
CREATE INDEX IF NOT EXISTS idx_snapshot_items_sha1 ON snapshot_items(snapshot_id, sha1);

CREATE TABLE IF NOT EXISTS rulesets (
	id             TEXT PRIMARY KEY,
	version        INTEGER NOT NULL UNIQUE,
	parent_version INTEGER NOT NULL DEFAULT 0,
	content_hash   TEXT NOT NULL,
	author         TEXT NOT NULL DEFAULT 'user', -- user | patch | import | system
	summary        TEXT NOT NULL DEFAULT '',
	body_yaml      TEXT NOT NULL,
	created_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plans (
	id              TEXT PRIMARY KEY,
	lineage_id      TEXT NOT NULL,
	revision        INTEGER NOT NULL DEFAULT 1,
	snapshot_id     TEXT NOT NULL DEFAULT '',
	ruleset_version INTEGER NOT NULL DEFAULT 0,
	kind            TEXT NOT NULL, -- apply | rollback | purge
	backend         TEXT NOT NULL,
	library_root    TEXT NOT NULL DEFAULT '',
	status          TEXT NOT NULL, -- draft | approved | running | completed | partial | aborted | interrupted | discarded
	content_hash    TEXT NOT NULL,
	stats_js        TEXT NOT NULL DEFAULT '{}',
	conflicts_js    TEXT NOT NULL DEFAULT '[]',
	decisions_js    TEXT NOT NULL DEFAULT '[]',
	approved_by     TEXT NOT NULL DEFAULT '',
	approved_at     TEXT NOT NULL DEFAULT '',
	created_at      TEXT NOT NULL,
	updated_at      TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_plans_lineage ON plans(lineage_id, revision);

CREATE TABLE IF NOT EXISTS plan_operations (
	plan_id         TEXT NOT NULL,
	seq             INTEGER NOT NULL,
	op_type         TEXT NOT NULL,
	unit_id         TEXT NOT NULL DEFAULT '',
	src_ref_js      TEXT NOT NULL,
	dst_parent_js   TEXT NOT NULL DEFAULT '{}',
	dst_name        TEXT NOT NULL DEFAULT '',
	precondition_js TEXT NOT NULL DEFAULT '{}',
	inverse_js      TEXT NOT NULL DEFAULT '{}',
	reversible      INTEGER NOT NULL DEFAULT 1,
	destructive     INTEGER NOT NULL DEFAULT 0,
	depends_on_js   TEXT NOT NULL DEFAULT '[]',
	wave            INTEGER NOT NULL DEFAULT 1,
	rule_id         TEXT NOT NULL DEFAULT '',
	reason          TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (plan_id, seq)
);

CREATE TABLE IF NOT EXISTS plan_overrides (
	id           TEXT PRIMARY KEY,
	plan_lineage TEXT NOT NULL,
	stable_key   TEXT NOT NULL,
	field        TEXT NOT NULL, -- category | target | name | exclude | pin | collection
	value        TEXT NOT NULL,
	author       TEXT NOT NULL DEFAULT 'user',
	created_at   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_overrides_lineage ON plan_overrides(plan_lineage);

CREATE TABLE IF NOT EXISTS runs (
	id               TEXT PRIMARY KEY,
	plan_id          TEXT NOT NULL,
	kind             TEXT NOT NULL, -- apply | rollback | purge
	backend          TEXT NOT NULL,
	library_root     TEXT NOT NULL DEFAULT '',
	status           TEXT NOT NULL, -- running | paused | completed | partial | aborted | interrupted
	started_at       TEXT NOT NULL,
	ended_at         TEXT NOT NULL DEFAULT '',
	counters_js      TEXT NOT NULL DEFAULT '{}',
	canary_result_js TEXT NOT NULL DEFAULT '{}',
	pause_reason     TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_runs_started ON runs(started_at DESC);

CREATE TABLE IF NOT EXISTS journal_entries (
	run_id     TEXT NOT NULL,
	seq        INTEGER NOT NULL,
	phase      TEXT NOT NULL, -- intent | applied | failed | skipped | reverted
	ts         TEXT NOT NULL,
	op         TEXT NOT NULL,
	backend    TEXT NOT NULL,
	entry_js   TEXT NOT NULL,
	reversible INTEGER NOT NULL DEFAULT 1
);
CREATE INDEX IF NOT EXISTS idx_journal_run ON journal_entries(run_id, seq);

CREATE TABLE IF NOT EXISTS library_index (
	backend      TEXT NOT NULL,
	library_root TEXT NOT NULL,
	sha1         TEXT NOT NULL,
	size         INTEGER NOT NULL,
	ref          TEXT NOT NULL,
	name         TEXT NOT NULL,
	updated_at   TEXT NOT NULL,
	PRIMARY KEY (backend, library_root, ref)
);
CREATE INDEX IF NOT EXISTS idx_lib_idx_sha1 ON library_index(backend, library_root, sha1, size);

CREATE TABLE IF NOT EXISTS handoff_consumed (
	manifest_id TEXT PRIMARY KEY,
	status      TEXT NOT NULL, -- accepted | stale | ignored | error
	backend     TEXT NOT NULL,
	output_ref  TEXT NOT NULL,
	plan_id     TEXT NOT NULL DEFAULT '',
	detail      TEXT NOT NULL DEFAULT '',
	manifest_js TEXT NOT NULL,
	consumed_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS rule_patches (
	id          TEXT PRIMARY KEY,
	source      TEXT NOT NULL DEFAULT 'external',
	status      TEXT NOT NULL DEFAULT 'pending', -- pending | applied | rejected
	patch_js    TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	resolved_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS event_logs (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	level      TEXT NOT NULL,
	topic      TEXT NOT NULL,
	message    TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_event_logs_ts ON event_logs(id DESC);
`,
	},
	{
		version: 2,
		name:    "folder_policies_state_machine",
		sql: `
CREATE TABLE IF NOT EXISTS folder_policies (
	id         TEXT PRIMARY KEY,
	backend    TEXT NOT NULL,
	folder_key TEXT NOT NULL,
	name       TEXT NOT NULL DEFAULT '',
	rel_path   TEXT NOT NULL DEFAULT '',
	policy     TEXT NOT NULL,
	note       TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	UNIQUE(backend, folder_key)
);
CREATE INDEX IF NOT EXISTS idx_folder_policies_backend ON folder_policies(backend);
`,
	},
	{
		version: 3,
		name:    "handoff_retry_state",
		sql: `
ALTER TABLE handoff_consumed ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE handoff_consumed ADD COLUMN scan_job_id TEXT NOT NULL DEFAULT '';
ALTER TABLE handoff_consumed ADD COLUMN next_retry_unix INTEGER NOT NULL DEFAULT 0;
`,
	},
}

func (s *Store) migrate() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if _, err := s.writeDB.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	var cur int
	_ = s.writeDB.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&cur)

	for _, m := range migrations {
		if m.version <= cur {
			continue
		}
		if cur > 0 {
			if err := s.backupBeforeMigration(cur, m.version); err != nil {
				return fmt.Errorf("backup before migration %d: %w", m.version, err)
			}
		}
		tx, err := s.writeDB.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, name, applied_at) VALUES(?, ?, ?)`, m.version, m.name, id.NowUTC()); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		cur = m.version
	}
	return nil
}
