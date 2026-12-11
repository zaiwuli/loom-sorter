package storage

// Source defines a scanning/intake source (handoff | manual | schedule).
type Source struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Kind      string   `json:"kind"` // handoff | manual | schedule
	Backend   string   `json:"backend"` // local | p115
	RootRef   string   `json:"root_ref"`
	CronExpr  string   `json:"cron_expr,omitempty"`
	Policy    string   `json:"policy"` // plan_only | auto_safe_only
	Include   []string `json:"include,omitempty"`
	Exclude   []string `json:"exclude,omitempty"`
	Enabled   bool     `json:"enabled"`
	CreatedAt string   `json:"created_at"`
	UpdatedAt string   `json:"updated_at"`
}

// ScanCursor tracks resumable directory traversal state for a ScanJob.
type ScanCursor struct {
	Queue      []ScanQueueEntry `json:"queue,omitempty"`
	Scanned    int              `json:"scanned"`
	DirsVisited int             `json:"dirs_visited"`
	Requests   int              `json:"requests"`
}

// ScanQueueEntry is one pending directory in the resumable scan BFS queue.
type ScanQueueEntry struct {
	Ref          string `json:"ref"`
	RelPath      string `json:"rel_path"`
	ParentItemID string `json:"parent_item_id"`
	Depth        int    `json:"depth"`
	Name         string `json:"name"`
	// Offset is the number of entries of this directory already consumed by a
	// previous truncated pass (item cap hit mid-listing). Resuming skips them
	// instead of dropping the directory's tail.
	Offset int `json:"offset,omitempty"`
}

// ScanJob tracks an in-progress, truncated, or completed directory scan.
type ScanJob struct {
	ID             string     `json:"id"`
	SourceID       string     `json:"source_id,omitempty"`
	Backend        string     `json:"backend"`
	RootRef        string     `json:"root_ref"`
	Status         string     `json:"status"` // running | completed | truncated | failed
	Cursor         ScanCursor `json:"cursor"`
	TimeBudgetSec  int        `json:"time_budget_sec"`
	MaxDirs        int        `json:"max_dirs"`
	MaxItems       int        `json:"max_items"`
	Truncated      bool       `json:"truncated"`
	TruncateReason string     `json:"truncate_reason,omitempty"`
	SnapshotID     string     `json:"snapshot_id,omitempty"`
	ErrorMsg       string     `json:"error_msg,omitempty"`
	CreatedAt      string     `json:"created_at"`
	UpdatedAt      string     `json:"updated_at"`
}

// DirNode records directory hierarchy metadata inside a Snapshot for safe empty-dir cleanup & ancestor CID lookup.
type DirNode struct {
	ItemID       string `json:"item_id"`
	ParentItemID string `json:"parent_item_id,omitempty"`
	Ref          string `json:"ref"`
	Name         string `json:"name"`
	RelPath      string `json:"rel_path"`
	Depth        int    `json:"depth"`
	Protected    bool   `json:"protected"`
	Locked       bool   `json:"locked"`
}

// Snapshot is an immutable directory state captured by a ScanJob or external text tree.
type Snapshot struct {
	ID          string         `json:"id"`
	ScanJobID   string         `json:"scan_job_id,omitempty"`
	Backend     string         `json:"backend"`
	RootRef     string         `json:"root_ref"`
	ItemCount   int            `json:"item_count"`
	Complete    bool           `json:"complete"`
	ContentHash string         `json:"content_hash"`
	DirNodes    []DirNode      `json:"dir_nodes,omitempty"`
	Items       []SnapshotItem `json:"items,omitempty"`
	CreatedAt   string         `json:"created_at"`
}

// BackendRef identifies a file or directory on local disk or 115 cloud.
type BackendRef struct {
	Path      string `json:"path,omitempty"`
	FID       string `json:"fid,omitempty"`
	ParentCID string `json:"parent_cid,omitempty"`
	PickCode  string `json:"pickcode,omitempty"`
}

// RefString returns a canonical string identifier for a BackendRef.
func (r BackendRef) RefString() string {
	if r.FID != "" {
		return "fid:" + r.FID
	}
	return r.Path
}

// ItemFlags holds boolean classification flags discovered during scanning.
type ItemFlags struct {
	Hidden    bool `json:"hidden,omitempty"`
	System    bool `json:"system,omitempty"`
	Temp      bool `json:"temp,omitempty"`
	Protected bool `json:"protected,omitempty"`
	EmptyDir  bool `json:"empty_dir,omitempty"`
	Locked    bool `json:"locked,omitempty"`
}

// SnapshotItem represents one file or directory captured in a Snapshot.
type SnapshotItem struct {
	SnapshotID   string     `json:"snapshot_id"`
	ItemID       string     `json:"item_id"`
	StableKey    string     `json:"stable_key"`
	BackendRef   BackendRef `json:"backend_ref"`
	ParentItemID string     `json:"parent_item_id,omitempty"`
	Name         string     `json:"name"`
	RelPath      string     `json:"rel_path"`
	Kind         string     `json:"kind"` // file | dir
	Size         int64      `json:"size"`
	Mtime        string     `json:"mtime,omitempty"`
	SHA1         string     `json:"sha1,omitempty"`
	Ext          string     `json:"ext,omitempty"`
	MediaType    string     `json:"media_type,omitempty"`
	Depth        int        `json:"depth"`
	Flags        ItemFlags  `json:"flags"`
}

// RuleSetRecord is a versioned, immutable ruleset stored in SQLite.
type RuleSetRecord struct {
	ID            string `json:"id"`
	Version       int    `json:"version"`
	ParentVersion int    `json:"parent_version"`
	ContentHash   string `json:"content_hash"`
	Author        string `json:"author"`
	Summary       string `json:"summary,omitempty"`
	BodyYAML      string `json:"body_yaml"`
	CreatedAt     string `json:"created_at"`
}

// PlanStats summarizes operations and risk flags of a Plan.
type PlanStats struct {
	TotalUnits         int            `json:"total_units"`
	TotalOps           int            `json:"total_ops"`
	SafeMoveOps        int            `json:"safe_move_ops"`
	ReviewRequired     int            `json:"review_required"`
	LockedCount        int            `json:"locked_count"`
	BlockingConflicts  int            `json:"blocking_conflicts"`
	WarningCount       int            `json:"warning_count"`
	DestructiveCount   int            `json:"destructive_count"`
	IrreversibleCount  int            `json:"irreversible_count"`
	TrashCount         int            `json:"trash_count"`
	QuarantineCount    int            `json:"quarantine_count"`
	MergeCount         int            `json:"merge_count"`
	RmdirEmptyCount    int            `json:"rmdir_empty_count"`
	ByOpType           map[string]int `json:"by_op_type,omitempty"`
}

// PlanConflict describes a warning or blocking conflict discovered during planning.
type PlanConflict struct {
	Code     string `json:"code"` // TARGET_EXISTS_FILE | TARGET_EXISTS_DUP | TARGET_EXISTS_DIR | INTRA_PLAN_COLLISION | CYCLE | TEMPLATE_UNRESOLVED | AMBIGUOUS_RULE | DRIFTED | IRREVERSIBLE
	Blocking bool   `json:"blocking"`
	UnitID   string `json:"unit_id,omitempty"`
	Seq      int    `json:"seq,omitempty"`
	Target   string `json:"target,omitempty"`
	Message  string `json:"message"`
}

// PlanOperation is one atomic planned mutation with precondition & precomputed inverse.
type PlanOperation struct {
	PlanID       string     `json:"plan_id"`
	Seq          int        `json:"seq"`
	OpType       string     `json:"op_type"` // mkdir | move | rename | move_rename | merge_into | trash | quarantine | rmdir_empty | purge
	UnitID       string     `json:"unit_id,omitempty"`
	SrcRef       BackendRef `json:"src_ref"`
	DstParentRef BackendRef `json:"dst_parent_ref"`
	DstName      string     `json:"dst_name"`
	Precondition JournalPre `json:"precondition"`
	Inverse      JournalRef `json:"inverse"`
	Reversible   bool       `json:"reversible"`
	Destructive  bool       `json:"destructive"`
	DependsOn    []int      `json:"depends_on,omitempty"`
	Wave         int        `json:"wave"`
	RuleID       string     `json:"rule_id,omitempty"`
	Reason       string     `json:"reason,omitempty"`
}

// PlanRecord is an immutable revision of an apply, rollback, or purge plan.
type PlanRecord struct {
	ID             string          `json:"id"`
	LineageID      string          `json:"lineage_id"`
	Revision       int             `json:"revision"`
	SnapshotID     string          `json:"snapshot_id,omitempty"`
	RuleSetVersion int             `json:"ruleset_version"`
	Kind           string          `json:"kind"` // apply | rollback | purge
	Backend        string          `json:"backend"`
	LibraryRoot    string          `json:"library_root"`
	Status         string          `json:"status"` // draft | approved | running | completed | partial | aborted | interrupted | discarded
	ContentHash    string          `json:"content_hash"`
	Stats          PlanStats       `json:"stats"`
	Conflicts      []PlanConflict  `json:"conflicts,omitempty"`
	DecisionsJSON  string          `json:"-"`
	Operations     []PlanOperation `json:"operations,omitempty"`
	ApprovedBy     string          `json:"approved_by,omitempty"`
	ApprovedAt     string          `json:"approved_at,omitempty"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
}

// PlanOverride records a manual user override bound to stable_key.
type PlanOverride struct {
	ID          string `json:"id"`
	PlanLineage string `json:"plan_lineage"`
	StableKey   string `json:"stable_key"`
	Field       string `json:"field"` // category | target | name | exclude | pin | collection
	Value       string `json:"value"`
	Author      string `json:"author"`
	CreatedAt   string `json:"created_at"`
}

// RunCounters tracks live execution progress.
type RunCounters struct {
	Total       int `json:"total"`
	Applied     int `json:"applied"`
	Failed      int `json:"failed"`
	Skipped     int `json:"skipped"`
	Stale       int `json:"stale"`
	Verified    int `json:"verified"`
	EmptyCleaned int `json:"empty_cleaned"`
	CurrentWave int `json:"current_wave"`
	TotalWaves  int `json:"total_waves"`
}

// CanaryResult summarizes the Canary wave (≤50 ops) outcome.
type CanaryResult struct {
	Total   int    `json:"total"`
	Applied int    `json:"applied"`
	Failed  int    `json:"failed"`
	Passed  bool   `json:"passed"`
	Reason  string `json:"reason,omitempty"`
}

// RunRecord tracks one execution of an approved Plan.
type RunRecord struct {
	ID           string       `json:"id"`
	PlanID       string       `json:"plan_id"`
	Kind         string       `json:"kind"`
	Backend      string       `json:"backend"`
	LibraryRoot  string       `json:"library_root"`
	Status       string       `json:"status"` // running | paused | completed | partial | aborted | interrupted
	StartedAt    string       `json:"started_at"`
	EndedAt      string       `json:"ended_at,omitempty"`
	Counters     RunCounters  `json:"counters"`
	CanaryResult CanaryResult `json:"canary_result"`
	PauseReason  string       `json:"pause_reason,omitempty"`
}

// LibraryIndexEntry stores SHA1 fingerprints of the organized media library for duplicate detection.
type LibraryIndexEntry struct {
	Backend     string `json:"backend"`
	LibraryRoot string `json:"library_root"`
	SHA1        string `json:"sha1"`
	Size        int64  `json:"size"`
	Ref         string `json:"ref"`
	Name        string `json:"name"`
	UpdatedAt   string `json:"updated_at"`
}

// HandoffConsumed records a consumed Loom Handoff v1 manifest.
type HandoffConsumed struct {
	ManifestID string `json:"manifest_id"`
	Status     string `json:"status"` // accepted | queued | stale | ignored | error
	Backend    string `json:"backend"`
	OutputRef  string `json:"output_ref"`
	PlanID     string `json:"plan_id,omitempty"`
	Detail     string `json:"detail,omitempty"`
	ManifestJS string `json:"manifest_js,omitempty"`
	ConsumedAt string `json:"consumed_at"`
	// Attempts counts failed processing attempts (error/stale); after the
	// quarantine threshold the manifest is dead-lettered (status quarantined).
	Attempts int `json:"attempts,omitempty"`
	// ScanJobID is the resumable scan job for this manifest's output, so a
	// retry resumes scanning instead of restarting (and re-burning budget).
	ScanJobID string `json:"scan_job_id,omitempty"`
	// NextRetryUnix gates background retries with exponential backoff.
	NextRetryUnix int64 `json:"next_retry_unix,omitempty"`
	// LoomTaskID/Title/ErrorMessage are read-time projections parsed from
	// ManifestJS (not DB columns) so the inbox UI can link a manifest back
	// to its Loom task and show the archive name.
	LoomTaskID   string `json:"loom_task_id,omitempty"`
	Title        string `json:"title,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// RulePatchRecord stores an incoming additive RulePatch proposal.
type RulePatchRecord struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	Status     string `json:"status"` // pending | applied | rejected
	PatchJSON  string `json:"patch_json"`
	CreatedAt  string `json:"created_at"`
	ResolvedAt string `json:"resolved_at,omitempty"`
}

// APIToken stores a SHA-256 hashed Bearer token.
type APIToken struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	TokenHash string `json:"-"`
	Scope     string `json:"scope"`
	CreatedAt string `json:"created_at"`
	LastUsed  string `json:"last_used,omitempty"`
}

// EventLogEntry is a persisted system event log line.
type EventLogEntry struct {
	ID        int64  `json:"id"`
	Level     string `json:"level"`
	Topic     string `json:"topic"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}

const (
	FolderPolicyKeepWhole = "KEEP_WHOLE"
	FolderPolicyUnpack    = "UNPACK"
	FolderPolicyStaging   = "STAGING"
)

// FolderPolicy persists a package-boundary decision for a specific directory.
type FolderPolicy struct {
	ID        string `json:"id"`
	Backend   string `json:"backend"`    // local | p115
	FolderKey string `json:"folder_key"` // stable_key / normalized path / p115:<cid>
	Name      string `json:"name"`
	RelPath   string `json:"rel_path"`
	Policy    string `json:"policy"` // KEEP_WHOLE | UNPACK | STAGING
	Note      string `json:"note,omitempty"`
	UpdatedAt string `json:"updated_at"`
}
