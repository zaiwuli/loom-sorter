package storage

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zaiwuli/loom-sorter/internal/id"
)

// --- Sources ---

func (s *Store) SaveSource(src Source) (Source, error) {
	now := id.NowUTC()
	if src.ID == "" {
		src.ID = id.NewULID()
		src.CreatedAt = now
	}
	src.UpdatedAt = now
	if src.Policy == "" {
		src.Policy = "plan_only"
	}
	inc, _ := json.Marshal(src.Include)
	exc, _ := json.Marshal(src.Exclude)
	en := 0
	if src.Enabled {
		en = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO sources(id, name, kind, backend, root_ref, cron_expr, policy, include_js, exclude_js, enabled, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, kind=excluded.kind, backend=excluded.backend, root_ref=excluded.root_ref,
			cron_expr=excluded.cron_expr, policy=excluded.policy, include_js=excluded.include_js,
			exclude_js=excluded.exclude_js, enabled=excluded.enabled, updated_at=excluded.updated_at`,
		src.ID, src.Name, src.Kind, src.Backend, src.RootRef, src.CronExpr, src.Policy, string(inc), string(exc), en, src.CreatedAt, src.UpdatedAt,
	)
	return src, err
}

func (s *Store) ListSources() ([]Source, error) {
	rows, err := s.readDB.Query(`SELECT id, name, kind, backend, root_ref, cron_expr, policy, include_js, exclude_js, enabled, created_at, updated_at FROM sources ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Source
	for rows.Next() {
		var src Source
		var inc, exc string
		var en int
		if err := rows.Scan(&src.ID, &src.Name, &src.Kind, &src.Backend, &src.RootRef, &src.CronExpr, &src.Policy, &inc, &exc, &en, &src.CreatedAt, &src.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(inc), &src.Include)
		_ = json.Unmarshal([]byte(exc), &src.Exclude)
		src.Enabled = en != 0
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *Store) GetSource(srcID string) (Source, bool, error) {
	var src Source
	var inc, exc string
	var en int
	err := s.readDB.QueryRow(`SELECT id, name, kind, backend, root_ref, cron_expr, policy, include_js, exclude_js, enabled, created_at, updated_at FROM sources WHERE id = ?`, srcID).
		Scan(&src.ID, &src.Name, &src.Kind, &src.Backend, &src.RootRef, &src.CronExpr, &src.Policy, &inc, &exc, &en, &src.CreatedAt, &src.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return src, false, nil
	}
	if err != nil {
		return src, false, err
	}
	_ = json.Unmarshal([]byte(inc), &src.Include)
	_ = json.Unmarshal([]byte(exc), &src.Exclude)
	src.Enabled = en != 0
	return src, true, nil
}

func (s *Store) DeleteSource(srcID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM sources WHERE id = ?`, srcID)
	return err
}

// --- ScanJobs & Snapshots ---

func (s *Store) SaveScanJob(job ScanJob) error {
	curJS, _ := json.Marshal(job.Cursor)
	trunc := 0
	if job.Truncated {
		trunc = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO scan_jobs(id, source_id, backend, root_ref, status, cursor_js, time_budget_sec, max_dirs, max_items, truncated, truncate_reason, snapshot_id, error_msg, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status=excluded.status, cursor_js=excluded.cursor_js, truncated=excluded.truncated,
			truncate_reason=excluded.truncate_reason, snapshot_id=excluded.snapshot_id, error_msg=excluded.error_msg, updated_at=excluded.updated_at`,
		job.ID, job.SourceID, job.Backend, job.RootRef, job.Status, string(curJS), job.TimeBudgetSec, job.MaxDirs, job.MaxItems, trunc, job.TruncateReason, job.SnapshotID, job.ErrorMsg, job.CreatedAt, job.UpdatedAt,
	)
	return err
}

func (s *Store) GetScanJob(jobID string) (ScanJob, bool, error) {
	var j ScanJob
	var curJS string
	var trunc int
	err := s.readDB.QueryRow(`SELECT id, source_id, backend, root_ref, status, cursor_js, time_budget_sec, max_dirs, max_items, truncated, truncate_reason, snapshot_id, error_msg, created_at, updated_at FROM scan_jobs WHERE id = ?`, jobID).
		Scan(&j.ID, &j.SourceID, &j.Backend, &j.RootRef, &j.Status, &curJS, &j.TimeBudgetSec, &j.MaxDirs, &j.MaxItems, &trunc, &j.TruncateReason, &j.SnapshotID, &j.ErrorMsg, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return j, false, nil
	}
	if err != nil {
		return j, false, err
	}
	_ = json.Unmarshal([]byte(curJS), &j.Cursor)
	j.Truncated = trunc != 0
	return j, true, nil
}

func (s *Store) ListScanJobs(limit int) ([]ScanJob, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.Query(`SELECT id, source_id, backend, root_ref, status, cursor_js, time_budget_sec, max_dirs, max_items, truncated, truncate_reason, snapshot_id, error_msg, created_at, updated_at FROM scan_jobs ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScanJob
	for rows.Next() {
		var j ScanJob
		var curJS string
		var trunc int
		if err := rows.Scan(&j.ID, &j.SourceID, &j.Backend, &j.RootRef, &j.Status, &curJS, &j.TimeBudgetSec, &j.MaxDirs, &j.MaxItems, &trunc, &j.TruncateReason, &j.SnapshotID, &j.ErrorMsg, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(curJS), &j.Cursor)
		j.Truncated = trunc != 0
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) SaveSnapshot(snap Snapshot) error {
	dirJS, _ := json.Marshal(snap.DirNodes)
	comp := 0
	if snap.Complete {
		comp = 1
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO snapshots(id, scan_job_id, backend, root_ref, item_count, complete, content_hash, dir_nodes_js, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.ScanJobID, snap.Backend, snap.RootRef, len(snap.Items), comp, snap.ContentHash, string(dirJS), snap.CreatedAt); err != nil {
		_ = tx.Rollback()
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO snapshot_items(snapshot_id, item_id, stable_key, backend_ref_js, parent_item_id, name, rel_path, kind, size, mtime, sha1, ext, media_type, depth, flags_js) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, it := range snap.Items {
		refJS, _ := json.Marshal(it.BackendRef)
		flgJS, _ := json.Marshal(it.Flags)
		if _, err := stmt.Exec(snap.ID, it.ItemID, it.StableKey, string(refJS), it.ParentItemID, it.Name, it.RelPath, it.Kind, it.Size, it.Mtime, it.SHA1, it.Ext, it.MediaType, it.Depth, string(flgJS)); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetSnapshot(snapID string, includeItems bool) (Snapshot, bool, error) {
	var snap Snapshot
	var dirJS string
	var comp int
	err := s.readDB.QueryRow(`SELECT id, scan_job_id, backend, root_ref, item_count, complete, content_hash, dir_nodes_js, created_at FROM snapshots WHERE id = ?`, snapID).
		Scan(&snap.ID, &snap.ScanJobID, &snap.Backend, &snap.RootRef, &snap.ItemCount, &comp, &snap.ContentHash, &dirJS, &snap.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return snap, false, nil
	}
	if err != nil {
		return snap, false, err
	}
	snap.Complete = comp != 0
	_ = json.Unmarshal([]byte(dirJS), &snap.DirNodes)
	if !includeItems {
		return snap, true, nil
	}
	rows, err := s.readDB.Query(`SELECT item_id, stable_key, backend_ref_js, parent_item_id, name, rel_path, kind, size, mtime, sha1, ext, media_type, depth, flags_js FROM snapshot_items WHERE snapshot_id = ? ORDER BY depth ASC, rel_path ASC`, snapID)
	if err != nil {
		return snap, true, err
	}
	defer rows.Close()
	for rows.Next() {
		var it SnapshotItem
		var refJS, flgJS string
		it.SnapshotID = snapID
		if err := rows.Scan(&it.ItemID, &it.StableKey, &refJS, &it.ParentItemID, &it.Name, &it.RelPath, &it.Kind, &it.Size, &it.Mtime, &it.SHA1, &it.Ext, &it.MediaType, &it.Depth, &flgJS); err != nil {
			return snap, true, err
		}
		_ = json.Unmarshal([]byte(refJS), &it.BackendRef)
		_ = json.Unmarshal([]byte(flgJS), &it.Flags)
		snap.Items = append(snap.Items, it)
	}
	return snap, true, rows.Err()
}

// DeleteSnapshot removes a snapshot and its items (used to prune intermediate
// snapshots written by multi-pass resume scans).
func (s *Store) DeleteSnapshot(snapID string) error {
	if snapID == "" {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM snapshot_items WHERE snapshot_id = ?`, snapID); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`DELETE FROM snapshots WHERE id = ?`, snapID); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) LatestSnapshot() (Snapshot, bool, error) {
	var snapID string
	err := s.readDB.QueryRow(`SELECT id FROM snapshots ORDER BY created_at DESC LIMIT 1`).Scan(&snapID)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, err
	}
	return s.GetSnapshot(snapID, true)
}

func (s *Store) ListSnapshots(limit int) ([]Snapshot, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.readDB.Query(`SELECT id, scan_job_id, backend, root_ref, item_count, complete, content_hash, created_at FROM snapshots ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Snapshot
	for rows.Next() {
		var sn Snapshot
		var comp int
		if err := rows.Scan(&sn.ID, &sn.ScanJobID, &sn.Backend, &sn.RootRef, &sn.ItemCount, &comp, &sn.ContentHash, &sn.CreatedAt); err != nil {
			return nil, err
		}
		sn.Complete = comp != 0
		out = append(out, sn)
	}
	return out, rows.Err()
}

// --- RuleSets (immutable versioned) ---

func (s *Store) CreateRuleSetVersion(parentVer int, author, summary, bodyYAML string) (RuleSetRecord, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var maxVer int
	_ = s.writeDB.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM rulesets`).Scan(&maxVer)
	rec := RuleSetRecord{
		ID:            id.NewULID(),
		Version:       maxVer + 1,
		ParentVersion: parentVer,
		ContentHash:   id.SHA256Hex([]byte(bodyYAML)),
		Author:        author,
		Summary:       summary,
		BodyYAML:      bodyYAML,
		CreatedAt:     id.NowUTC(),
	}
	_, err := s.writeDB.Exec(`INSERT INTO rulesets(id, version, parent_version, content_hash, author, summary, body_yaml, created_at) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID, rec.Version, rec.ParentVersion, rec.ContentHash, rec.Author, rec.Summary, rec.BodyYAML, rec.CreatedAt)
	return rec, err
}

func (s *Store) LatestRuleSet() (RuleSetRecord, bool, error) {
	var r RuleSetRecord
	err := s.readDB.QueryRow(`SELECT id, version, parent_version, content_hash, author, summary, body_yaml, created_at FROM rulesets ORDER BY version DESC LIMIT 1`).
		Scan(&r.ID, &r.Version, &r.ParentVersion, &r.ContentHash, &r.Author, &r.Summary, &r.BodyYAML, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s *Store) GetRuleSetVersion(ver int) (RuleSetRecord, bool, error) {
	var r RuleSetRecord
	err := s.readDB.QueryRow(`SELECT id, version, parent_version, content_hash, author, summary, body_yaml, created_at FROM rulesets WHERE version = ?`, ver).
		Scan(&r.ID, &r.Version, &r.ParentVersion, &r.ContentHash, &r.Author, &r.Summary, &r.BodyYAML, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

func (s *Store) ListRuleSetVersions(limit int) ([]RuleSetRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.Query(`SELECT id, version, parent_version, content_hash, author, summary, body_yaml, created_at FROM rulesets ORDER BY version DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RuleSetRecord
	for rows.Next() {
		var r RuleSetRecord
		if err := rows.Scan(&r.ID, &r.Version, &r.ParentVersion, &r.ContentHash, &r.Author, &r.Summary, &r.BodyYAML, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Plans & Overrides ---

func (s *Store) SavePlan(p PlanRecord) error {
	statsJS, _ := json.Marshal(p.Stats)
	confJS, _ := json.Marshal(p.Conflicts)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT INTO plans(id, lineage_id, revision, snapshot_id, ruleset_version, kind, backend, library_root, status, content_hash, stats_js, conflicts_js, decisions_js, approved_by, approved_at, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.LineageID, p.Revision, p.SnapshotID, p.RuleSetVersion, p.Kind, p.Backend, p.LibraryRoot, p.Status, p.ContentHash,
		string(statsJS), string(confJS), p.DecisionsJSON, p.ApprovedBy, p.ApprovedAt, p.CreatedAt, p.UpdatedAt); err != nil {
		_ = tx.Rollback()
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT INTO plan_operations(plan_id, seq, op_type, unit_id, src_ref_js, dst_parent_js, dst_name, precondition_js, inverse_js, reversible, destructive, depends_on_js, wave, rule_id, reason)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, op := range p.Operations {
		srcJS, _ := json.Marshal(op.SrcRef)
		dstJS, _ := json.Marshal(op.DstParentRef)
		preJS, _ := json.Marshal(op.Precondition)
		invJS, _ := json.Marshal(op.Inverse)
		depJS, _ := json.Marshal(op.DependsOn)
		rev, dest := 0, 0
		if op.Reversible {
			rev = 1
		}
		if op.Destructive {
			dest = 1
		}
		if _, err := stmt.Exec(p.ID, op.Seq, op.OpType, op.UnitID, string(srcJS), string(dstJS), op.DstName, string(preJS), string(invJS), rev, dest, string(depJS), op.Wave, op.RuleID, op.Reason); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpdatePlanStatus(planID, status, approvedBy, approvedAt string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if approvedBy != "" || approvedAt != "" {
		_, err := s.writeDB.Exec(`UPDATE plans SET status=?, approved_by=?, approved_at=?, updated_at=? WHERE id=?`,
			status, approvedBy, approvedAt, id.NowUTC(), planID)
		return err
	}
	_, err := s.writeDB.Exec(`UPDATE plans SET status=?, updated_at=? WHERE id=?`, status, id.NowUTC(), planID)
	return err
}

func (s *Store) GetPlan(planID string, includeOps bool) (PlanRecord, bool, error) {
	var p PlanRecord
	var statsJS, confJS string
	err := s.readDB.QueryRow(`SELECT id, lineage_id, revision, snapshot_id, ruleset_version, kind, backend, library_root, status, content_hash, stats_js, conflicts_js, decisions_js, approved_by, approved_at, created_at, updated_at FROM plans WHERE id = ?`, planID).
		Scan(&p.ID, &p.LineageID, &p.Revision, &p.SnapshotID, &p.RuleSetVersion, &p.Kind, &p.Backend, &p.LibraryRoot, &p.Status, &p.ContentHash, &statsJS, &confJS, &p.DecisionsJSON, &p.ApprovedBy, &p.ApprovedAt, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	_ = json.Unmarshal([]byte(statsJS), &p.Stats)
	_ = json.Unmarshal([]byte(confJS), &p.Conflicts)
	if !includeOps {
		return p, true, nil
	}
	rows, err := s.readDB.Query(`SELECT seq, op_type, unit_id, src_ref_js, dst_parent_js, dst_name, precondition_js, inverse_js, reversible, destructive, depends_on_js, wave, rule_id, reason FROM plan_operations WHERE plan_id = ? ORDER BY seq ASC`, planID)
	if err != nil {
		return p, true, err
	}
	defer rows.Close()
	for rows.Next() {
		var op PlanOperation
		var srcJS, dstJS, preJS, invJS, depJS string
		var rev, dest int
		op.PlanID = planID
		if err := rows.Scan(&op.Seq, &op.OpType, &op.UnitID, &srcJS, &dstJS, &op.DstName, &preJS, &invJS, &rev, &dest, &depJS, &op.Wave, &op.RuleID, &op.Reason); err != nil {
			return p, true, err
		}
		_ = json.Unmarshal([]byte(srcJS), &op.SrcRef)
		_ = json.Unmarshal([]byte(dstJS), &op.DstParentRef)
		_ = json.Unmarshal([]byte(preJS), &op.Precondition)
		_ = json.Unmarshal([]byte(invJS), &op.Inverse)
		_ = json.Unmarshal([]byte(depJS), &op.DependsOn)
		op.Reversible = rev != 0
		op.Destructive = dest != 0
		p.Operations = append(p.Operations, op)
	}
	return p, true, rows.Err()
}

func (s *Store) ListPlans(limit int) ([]PlanRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.Query(`SELECT id, lineage_id, revision, snapshot_id, ruleset_version, kind, backend, library_root, status, content_hash, stats_js, conflicts_js, approved_by, approved_at, created_at, updated_at FROM plans ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanRecord
	for rows.Next() {
		var p PlanRecord
		var statsJS, confJS string
		if err := rows.Scan(&p.ID, &p.LineageID, &p.Revision, &p.SnapshotID, &p.RuleSetVersion, &p.Kind, &p.Backend, &p.LibraryRoot, &p.Status, &p.ContentHash, &statsJS, &confJS, &p.ApprovedBy, &p.ApprovedAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(statsJS), &p.Stats)
		_ = json.Unmarshal([]byte(confJS), &p.Conflicts)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) AddOverride(ov PlanOverride) (PlanOverride, error) {
	if ov.ID == "" {
		ov.ID = id.NewULID()
	}
	if ov.CreatedAt == "" {
		ov.CreatedAt = id.NowUTC()
	}
	if ov.Author == "" {
		ov.Author = "user"
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM plan_overrides WHERE plan_lineage = ? AND stable_key = ? AND field = ?`, ov.PlanLineage, ov.StableKey, ov.Field)
	if err != nil {
		return ov, err
	}
	_, err = s.writeDB.Exec(`INSERT INTO plan_overrides(id, plan_lineage, stable_key, field, value, author, created_at) VALUES(?, ?, ?, ?, ?, ?, ?)`,
		ov.ID, ov.PlanLineage, ov.StableKey, ov.Field, ov.Value, ov.Author, ov.CreatedAt)
	return ov, err
}

func (s *Store) ListOverrides(lineage string) ([]PlanOverride, error) {
	rows, err := s.readDB.Query(`SELECT id, plan_lineage, stable_key, field, value, author, created_at FROM plan_overrides WHERE plan_lineage = ? ORDER BY created_at ASC`, lineage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlanOverride
	for rows.Next() {
		var ov PlanOverride
		if err := rows.Scan(&ov.ID, &ov.PlanLineage, &ov.StableKey, &ov.Field, &ov.Value, &ov.Author, &ov.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ov)
	}
	return out, rows.Err()
}

// --- Runs ---

func (s *Store) SaveRun(r RunRecord) error {
	cntJS, _ := json.Marshal(r.Counters)
	canJS, _ := json.Marshal(r.CanaryResult)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO runs(id, plan_id, kind, backend, library_root, status, started_at, ended_at, counters_js, canary_result_js, pause_reason)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status=excluded.status, ended_at=excluded.ended_at, counters_js=excluded.counters_js,
			canary_result_js=excluded.canary_result_js, pause_reason=excluded.pause_reason`,
		r.ID, r.PlanID, r.Kind, r.Backend, r.LibraryRoot, r.Status, r.StartedAt, r.EndedAt, string(cntJS), string(canJS), r.PauseReason,
	)
	return err
}

func (s *Store) GetRun(runID string) (RunRecord, bool, error) {
	var r RunRecord
	var cntJS, canJS string
	err := s.readDB.QueryRow(`SELECT id, plan_id, kind, backend, library_root, status, started_at, ended_at, counters_js, canary_result_js, pause_reason FROM runs WHERE id = ?`, runID).
		Scan(&r.ID, &r.PlanID, &r.Kind, &r.Backend, &r.LibraryRoot, &r.Status, &r.StartedAt, &r.EndedAt, &cntJS, &canJS, &r.PauseReason)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	_ = json.Unmarshal([]byte(cntJS), &r.Counters)
	_ = json.Unmarshal([]byte(canJS), &r.CanaryResult)
	return r, true, nil
}

func (s *Store) ListRuns(limit int) ([]RunRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.Query(`SELECT id, plan_id, kind, backend, library_root, status, started_at, ended_at, counters_js, canary_result_js, pause_reason FROM runs ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		var r RunRecord
		var cntJS, canJS string
		if err := rows.Scan(&r.ID, &r.PlanID, &r.Kind, &r.Backend, &r.LibraryRoot, &r.Status, &r.StartedAt, &r.EndedAt, &cntJS, &canJS, &r.PauseReason); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(cntJS), &r.Counters)
		_ = json.Unmarshal([]byte(canJS), &r.CanaryResult)
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- LibraryIndex ---

func (s *Store) UpsertLibraryIndex(entries []LibraryIndexEntry) error {
	if len(entries) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.writeDB.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT INTO library_index(backend, library_root, sha1, size, ref, name, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(backend, library_root, ref) DO UPDATE SET
			sha1=excluded.sha1, size=excluded.size, name=excluded.name, updated_at=excluded.updated_at`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	now := id.NowUTC()
	for _, e := range entries {
		ts := e.UpdatedAt
		if ts == "" {
			ts = now
		}
		if _, err := stmt.Exec(e.Backend, e.LibraryRoot, strings.ToUpper(e.SHA1), e.Size, e.Ref, e.Name, ts); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) FindLibraryDuplicates(backend, libraryRoot string) (map[string]LibraryIndexEntry, error) {
	rows, err := s.readDB.Query(`SELECT sha1, size, ref, name, updated_at FROM library_index WHERE backend = ? AND library_root = ?`, backend, libraryRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]LibraryIndexEntry)
	for rows.Next() {
		var e LibraryIndexEntry
		e.Backend = backend
		e.LibraryRoot = libraryRoot
		if err := rows.Scan(&e.SHA1, &e.Size, &e.Ref, &e.Name, &e.UpdatedAt); err != nil {
			return nil, err
		}
		out[strings.ToUpper(e.SHA1)] = e
	}
	return out, rows.Err()
}

func (s *Store) CountLibraryIndex(backend, libraryRoot string) (int, error) {
	var n int
	err := s.readDB.QueryRow(`SELECT COUNT(*) FROM library_index WHERE backend = ? AND library_root = ?`, backend, libraryRoot).Scan(&n)
	return n, err
}

// --- Handoff Consumed ---

func (s *Store) IsHandoffConsumed(manifestID string) (bool, error) {
	var n int
	err := s.readDB.QueryRow(`SELECT COUNT(*) FROM handoff_consumed WHERE manifest_id = ?`, manifestID).Scan(&n)
	return n > 0, err
}

// HandoffConsumedStatus returns the recorded status for a manifest.
func (s *Store) HandoffConsumedStatus(manifestID string) (string, bool) {
	var st string
	err := s.readDB.QueryRow(`SELECT status FROM handoff_consumed WHERE manifest_id = ?`, manifestID).Scan(&st)
	if err != nil {
		return "", false
	}
	return st, true
}

// IsTerminalHandoffStatus reports whether a manifest must never be reprocessed.
// error/stale/queued are retryable (transient scan failure, summary mismatch that
// may resolve, or queued under queue_only awaiting an auto_preview/auto_safe policy).
// partial (auto_safe executed incompletely; plan exists for manual follow-up) and
// quarantined (attempt budget exhausted) are also terminal for polling/cursor.
func IsTerminalHandoffStatus(status string) bool {
	return status == "accepted" || status == "ignored" || status == "partial" || status == "quarantined"
}

const handoffConsumedCols = `manifest_id, status, backend, output_ref, plan_id, detail, manifest_js, consumed_at, attempts, scan_job_id, next_retry_unix`

func scanHandoffConsumed(rows *sql.Rows) (HandoffConsumed, error) {
	var rec HandoffConsumed
	err := rows.Scan(&rec.ManifestID, &rec.Status, &rec.Backend, &rec.OutputRef, &rec.PlanID, &rec.Detail, &rec.ManifestJS, &rec.ConsumedAt, &rec.Attempts, &rec.ScanJobID, &rec.NextRetryUnix)
	if err != nil {
		return rec, err
	}
	rec.enrichFromManifestJS()
	return rec, nil
}

// GetHandoffConsumed returns the stored record for one manifest, if any.
func (s *Store) GetHandoffConsumed(manifestID string) (HandoffConsumed, bool) {
	var rec HandoffConsumed
	err := s.readDB.QueryRow(`SELECT `+handoffConsumedCols+` FROM handoff_consumed WHERE manifest_id = ?`, manifestID).
		Scan(&rec.ManifestID, &rec.Status, &rec.Backend, &rec.OutputRef, &rec.PlanID, &rec.Detail, &rec.ManifestJS, &rec.ConsumedAt, &rec.Attempts, &rec.ScanJobID, &rec.NextRetryUnix)
	if err != nil {
		return HandoffConsumed{}, false
	}
	rec.enrichFromManifestJS()
	return rec, true
}

// ListHandoffRetryable returns manifests in retryable states (error/stale/queued)
// oldest first, so a later poll (or a policy change) can reprocess them from the
// stored ManifestJS without needing the source file/API to still carry them.
func (s *Store) ListHandoffRetryable(limit int) ([]HandoffConsumed, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.readDB.Query(`SELECT `+handoffConsumedCols+` FROM handoff_consumed WHERE status IN ('error','stale','queued') ORDER BY manifest_id ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HandoffConsumed{}
	for rows.Next() {
		rec, err := scanHandoffConsumed(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *Store) SaveHandoffConsumed(rec HandoffConsumed) error {
	if rec.ConsumedAt == "" {
		rec.ConsumedAt = id.NowUTC()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO handoff_consumed(manifest_id, status, backend, output_ref, plan_id, detail, manifest_js, consumed_at, attempts, scan_job_id, next_retry_unix)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(manifest_id) DO UPDATE SET
			status=excluded.status, backend=excluded.backend, output_ref=excluded.output_ref,
			plan_id=excluded.plan_id, detail=excluded.detail, manifest_js=excluded.manifest_js,
			consumed_at=excluded.consumed_at, attempts=excluded.attempts,
			scan_job_id=excluded.scan_job_id, next_retry_unix=excluded.next_retry_unix`,
		rec.ManifestID, rec.Status, rec.Backend, rec.OutputRef, rec.PlanID, rec.Detail, rec.ManifestJS, rec.ConsumedAt, rec.Attempts, rec.ScanJobID, rec.NextRetryUnix)
	return err
}

// enrichFromManifestJS projects task linkage fields for API consumers.
func (r *HandoffConsumed) enrichFromManifestJS() {
	r.ErrorMessage = r.Detail
	if strings.TrimSpace(r.ManifestJS) == "" {
		return
	}
	var parsed struct {
		TaskID string `json:"task_id"`
		Source struct {
			Name string `json:"name"`
		} `json:"source"`
	}
	if err := json.Unmarshal([]byte(r.ManifestJS), &parsed); err == nil {
		r.LoomTaskID = parsed.TaskID
		r.Title = parsed.Source.Name
	}
}

func (s *Store) ListHandoffConsumed(limit int) ([]HandoffConsumed, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.readDB.Query(`SELECT `+handoffConsumedCols+` FROM handoff_consumed ORDER BY manifest_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HandoffConsumed
	for rows.Next() {
		rec, err := scanHandoffConsumed(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// --- RulePatches ---

func (s *Store) SaveRulePatch(rec RulePatchRecord) error {
	if rec.ID == "" {
		rec.ID = id.NewULID()
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = id.NowUTC()
	}
	if rec.Status == "" {
		rec.Status = "pending"
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO rule_patches(id, source, status, patch_js, created_at, resolved_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, resolved_at=excluded.resolved_at`,
		rec.ID, rec.Source, rec.Status, rec.PatchJSON, rec.CreatedAt, rec.ResolvedAt)
	return err
}

func (s *Store) ListRulePatches(limit int) ([]RulePatchRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB.Query(`SELECT id, source, status, patch_js, created_at, resolved_at FROM rule_patches ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RulePatchRecord
	for rows.Next() {
		var r RulePatchRecord
		if err := rows.Scan(&r.ID, &r.Source, &r.Status, &r.PatchJSON, &r.CreatedAt, &r.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- API Tokens ---

func (s *Store) CreateAPIToken(name, rawToken, scope string) (APIToken, error) {
	if scope == "" {
		scope = "all"
	}
	tok := APIToken{
		ID:        id.NewULID(),
		Name:      name,
		TokenHash: id.SHA256Hex([]byte(rawToken)),
		Scope:     scope,
		CreatedAt: id.NowUTC(),
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`INSERT INTO api_tokens(id, name, token_hash, scope, created_at) VALUES(?, ?, ?, ?, ?)`,
		tok.ID, tok.Name, tok.TokenHash, tok.Scope, tok.CreatedAt)
	return tok, err
}

func (s *Store) ListAPITokens() ([]APIToken, error) {
	rows, err := s.readDB.Query(`SELECT id, name, scope, created_at, last_used FROM api_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &t.CreatedAt, &t.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAPIToken(tokID string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM api_tokens WHERE id = ?`, tokID)
	return err
}

func (s *Store) HasAnyAPIToken() bool {
	var n int
	_ = s.readDB.QueryRow(`SELECT COUNT(*) FROM api_tokens`).Scan(&n)
	return n > 0
}

func (s *Store) ValidateAPIToken(rawToken string) bool {
	want := id.SHA256Hex([]byte(rawToken))
	rows, err := s.readDB.Query(`SELECT id, token_hash FROM api_tokens`)
	if err != nil {
		return false
	}
	defer rows.Close()
	matchedID := ""
	for rows.Next() {
		var tid, h string
		if err := rows.Scan(&tid, &h); err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(h)) == 1 {
			matchedID = tid
		}
	}
	if matchedID == "" {
		return false
	}
	s.writeMu.Lock()
	_, _ = s.writeDB.Exec(`UPDATE api_tokens SET last_used = ? WHERE id = ?`, id.NowUTC(), matchedID)
	s.writeMu.Unlock()
	return true
}

// --- Event Logs ---

func (s *Store) AppendLog(level, topic, message string) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.writeDB.Exec(`INSERT INTO event_logs(level, topic, message, created_at) VALUES(?, ?, ?, ?)`, level, topic, message, id.NowUTC())
}

func (s *Store) ListLogs(limit int) ([]EventLogEntry, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.readDB.Query(`SELECT id, level, topic, message, created_at FROM event_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EventLogEntry
	for rows.Next() {
		var l EventLogEntry
		if err := rows.Scan(&l.ID, &l.Level, &l.Topic, &l.Message, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) ClearLogs() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM event_logs`)
	return err
}

// --- Folder Policies (Package Boundary State Machine) ---

func (s *Store) ListFolderPolicies(backend string) ([]FolderPolicy, error) {
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(backend) != "" {
		rows, err = s.readDB.Query(`SELECT id, backend, folder_key, name, rel_path, policy, note, updated_at FROM folder_policies WHERE backend = ? ORDER BY updated_at DESC`, strings.TrimSpace(backend))
	} else {
		rows, err = s.readDB.Query(`SELECT id, backend, folder_key, name, rel_path, policy, note, updated_at FROM folder_policies ORDER BY updated_at DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FolderPolicy
	for rows.Next() {
		var p FolderPolicy
		if err := rows.Scan(&p.ID, &p.Backend, &p.FolderKey, &p.Name, &p.RelPath, &p.Policy, &p.Note, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) UpsertFolderPolicy(p FolderPolicy) (FolderPolicy, error) {
	if p.ID == "" {
		p.ID = id.NewULID()
	}
	p.Backend = strings.TrimSpace(p.Backend)
	p.FolderKey = strings.TrimSpace(p.FolderKey)
	p.Policy = strings.ToUpper(strings.TrimSpace(p.Policy))
	p.UpdatedAt = id.NowUTC()
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`
		INSERT INTO folder_policies(id, backend, folder_key, name, rel_path, policy, note, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(backend, folder_key) DO UPDATE SET
			name=CASE WHEN excluded.name != '' THEN excluded.name ELSE folder_policies.name END,
			rel_path=CASE WHEN excluded.rel_path != '' THEN excluded.rel_path ELSE folder_policies.rel_path END,
			policy=excluded.policy,
			note=excluded.note,
			updated_at=excluded.updated_at`,
		p.ID, p.Backend, p.FolderKey, p.Name, p.RelPath, p.Policy, p.Note, p.UpdatedAt,
	)
	return p, err
}

func (s *Store) DeleteFolderPolicy(backend, folderKey string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.Exec(`DELETE FROM folder_policies WHERE backend = ? AND folder_key = ?`, strings.TrimSpace(backend), strings.TrimSpace(folderKey))
	return err
}
