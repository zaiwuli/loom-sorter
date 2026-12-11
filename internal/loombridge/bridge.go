package loombridge

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/id"
	_ "modernc.org/sqlite"
)

// LoomTask mirrors a task row in Loom's tasks table with resolved sortable target.
type LoomTask struct {
	ID              int64  `json:"id"`
	Kind            string `json:"kind"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	Stage           string `json:"stage"`
	Detail          string `json:"detail"`
	TargetCID       string `json:"target_cid"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
	ResolvedBackend string `json:"resolved_backend,omitempty"` // local | p115
	ResolvedRef     string `json:"resolved_ref,omitempty"`     // local path or 115 CID
	ResolvedLabel   string `json:"resolved_label,omitempty"`   // human-readable location
}

// State is a point-in-time read-only snapshot synced from /data/loom.db + /data/secret.key.
type State struct {
	Available          bool       `json:"available"`
	DBPath             string     `json:"db_path"`
	Error              string     `json:"error,omitempty"`
	LastSyncedAt       string     `json:"last_synced_at,omitempty"`
	P115Cookie         string     `json:"-"`
	HasP115Cookie      bool       `json:"has_p115_cookie"`
	CookieDecryptError string     `json:"cookie_decrypt_error,omitempty"`
	CloudRootCID       string     `json:"cloud_root_cid,omitempty"`
	CloudRootName      string     `json:"cloud_root_name,omitempty"`
	OfflineCID         string     `json:"offline_cid,omitempty"`
	OfflineName        string     `json:"offline_name,omitempty"`
	ExtractOutputCID   string     `json:"extract_output_cid,omitempty"`
	ExtractOutputName  string     `json:"extract_output_name,omitempty"`
	OriginalArchiveCID string     `json:"original_archive_cid,omitempty"`
	LocalMediaRoot     string     `json:"local_media_root,omitempty"`
	LocalWorkDir       string     `json:"local_work_dir,omitempty"`
	LocalExtractOutput string     `json:"local_extract_output,omitempty"`
	CircuitOpen        bool       `json:"circuit_open"`
	CircuitCode        string     `json:"circuit_code,omitempty"`
	CircuitUntilUnix   int64      `json:"circuit_until_unix,omitempty"`
	CircuitReopenAt    string     `json:"circuit_reopen_at,omitempty"`
	ActiveTaskCount    int        `json:"active_task_count"`
	ActiveLockedCIDs   []string   `json:"active_locked_cids,omitempty"`
	ActiveTasks        []LoomTask `json:"active_tasks,omitempty"`
	RecentCompleted    []LoomTask `json:"recent_completed,omitempty"`
	AllTasks           []LoomTask `json:"all_tasks,omitempty"`
}

// Bridge performs read-only hot-sync against Loom's shared /data/loom.db and /data/secret.key.
type Bridge struct {
	loomDataDir   string
	secretKeyHex  string
	onChange      func(prev, cur State)
	onTasksChange func(cur State)

	mu      sync.RWMutex
	state   State
	lastSig string
}

// New creates a read-only Loom bridge targeting loomDataDir.
func New(loomDataDir, loomSecretKeyHex string, onChange func(prev, cur State)) *Bridge {
	return &Bridge{
		loomDataDir:  strings.TrimSpace(loomDataDir),
		secretKeyHex: strings.TrimSpace(loomSecretKeyHex),
		onChange:     onChange,
		state: State{
			DBPath: filepath.Join(strings.TrimSpace(loomDataDir), "loom.db"),
		},
	}
}

// SetOnTasksChange registers a lightweight callback fired whenever Loom's task list changes
// (without reloading backend connections).
func (b *Bridge) SetOnTasksChange(fn func(cur State)) {
	b.mu.Lock()
	b.onTasksChange = fn
	b.mu.Unlock()
}

// State returns the latest synced Loom state.
func (b *Bridge) State() State {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.state
}

// SyncIfChanged checks file metadata of loom.db / loom.db-wal / secret.key and reloads only when changed.
func (b *Bridge) SyncIfChanged(ctx context.Context) (State, bool) {
	sig := b.fileSignature()
	b.mu.RLock()
	same := sig == b.lastSig && b.state.LastSyncedAt != ""
	cur := b.state
	b.mu.RUnlock()
	if same {
		if cur.CircuitOpen && cur.CircuitUntilUnix > 0 && cur.CircuitUntilUnix <= time.Now().Unix() {
			return b.SyncNow(ctx), true
		}
		return cur, false
	}
	return b.SyncNow(ctx), true
}

// SyncNow forces a read-only reload from loom.db and secret.key.
func (b *Bridge) SyncNow(ctx context.Context) State {
	next := b.readOnce(ctx)
	sig := b.fileSignature()

	b.mu.Lock()
	prev := b.state
	b.state = next
	b.lastSig = sig
	cb := b.onChange
	tcb := b.onTasksChange
	b.mu.Unlock()

	if cb != nil && stateChanged(prev, next) {
		cb(prev, next)
	} else if tcb != nil && tasksChanged(prev.AllTasks, next.AllTasks) {
		tcb(next)
	}
	return next
}

func (b *Bridge) fileSignature() string {
	if b.loomDataDir == "" {
		return ""
	}
	parts := make([]string, 0, 3)
	for _, name := range []string{"loom.db", "loom.db-wal", "secret.key"} {
		p := filepath.Join(b.loomDataDir, name)
		info, err := os.Stat(p)
		if err != nil {
			parts = append(parts, name+":missing")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s:%d:%d", name, info.Size(), info.ModTime().UnixNano()))
	}
	return strings.Join(parts, "|")
}

func stateChanged(a, b State) bool {
	return a.Available != b.Available ||
		a.P115Cookie != b.P115Cookie ||
		a.CloudRootCID != b.CloudRootCID ||
		a.ExtractOutputCID != b.ExtractOutputCID ||
		a.OriginalArchiveCID != b.OriginalArchiveCID ||
		a.LocalMediaRoot != b.LocalMediaRoot ||
		a.LocalExtractOutput != b.LocalExtractOutput ||
		a.CircuitOpen != b.CircuitOpen ||
		a.CircuitUntilUnix != b.CircuitUntilUnix
}

func tasksChanged(a, b []LoomTask) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Status != b[i].Status || a[i].Stage != b[i].Stage || a[i].UpdatedAt != b[i].UpdatedAt || a[i].TargetCID != b[i].TargetCID {
			return true
		}
	}
	return false
}

func (b *Bridge) readOnce(ctx context.Context) State {
	dbPath := filepath.Join(b.loomDataDir, "loom.db")
	st := State{
		DBPath:       dbPath,
		LastSyncedAt: id.NowUTC(),
	}
	if b.loomDataDir == "" {
		st.Error = "未配置 Loom 数据目录"
		return st
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			st.Error = "未检测到共享目录中的 loom.db"
		} else {
			st.Error = err.Error()
		}
		return st
	}

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(3000)&_pragma=query_only(ON)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		st.Error = "打开 loom.db 失败: " + err.Error()
		return st
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var ping int
	if err := db.QueryRowContext(ctx, `SELECT 1`).Scan(&ping); err != nil {
		st.Error = "读取 loom.db 失败: " + err.Error()
		return st
	}
	st.Available = true

	aead, keyErr := loadLoomAEAD(filepath.Join(b.loomDataDir, "secret.key"), b.secretKeyHex)

	var p115Cfg struct {
		Cookie        string `json:"cookie"`
		CookieSealed  string `json:"cookie_sealed"`
		HasCookie     bool   `json:"has_cookie"`
		CloudRootCID  string `json:"cloud_root_cid"`
		CloudRootName string `json:"cloud_root_name"`
		OfflineCID    string `json:"offline_cid"`
		OfflineName   string `json:"offline_name"`
	}
	if ok, _ := queryKVJSON(ctx, db, "p115_config", &p115Cfg); ok {
		st.CloudRootCID = strings.TrimSpace(p115Cfg.CloudRootCID)
		st.CloudRootName = strings.TrimSpace(p115Cfg.CloudRootName)
		st.OfflineCID = strings.TrimSpace(p115Cfg.OfflineCID)
		st.OfflineName = strings.TrimSpace(p115Cfg.OfflineName)
		if strings.TrimSpace(p115Cfg.CookieSealed) != "" {
			if keyErr != nil {
				st.CookieDecryptError = keyErr.Error()
			} else if plain, decErr := openAESGCM(aead, p115Cfg.CookieSealed); decErr != nil {
				st.CookieDecryptError = "Cookie 解密失败: " + decErr.Error()
			} else {
				st.P115Cookie = strings.TrimSpace(plain)
			}
		} else if strings.TrimSpace(p115Cfg.Cookie) != "" {
			st.P115Cookie = strings.TrimSpace(p115Cfg.Cookie)
		}
		st.HasP115Cookie = st.P115Cookie != ""
	}

	var unpackCfg struct {
		ExtractOutputCID   string `json:"extract_output_cid"`
		ExtractOutputName  string `json:"extract_output_name"`
		OriginalArchiveCID string `json:"original_archive_cid"`
	}
	if ok, _ := queryKVJSON(ctx, db, "unpack_config", &unpackCfg); ok {
		st.ExtractOutputCID = strings.TrimSpace(unpackCfg.ExtractOutputCID)
		st.ExtractOutputName = strings.TrimSpace(unpackCfg.ExtractOutputName)
		st.OriginalArchiveCID = strings.TrimSpace(unpackCfg.OriginalArchiveCID)
	}

	var localCfg struct {
		MediaRoot     string `json:"media_root"`
		WorkDir       string `json:"work_dir"`
		ExtractOutput string `json:"extract_output"`
	}
	if ok, _ := queryKVJSON(ctx, db, "local_paths_config", &localCfg); ok {
		st.LocalMediaRoot = strings.TrimSpace(localCfg.MediaRoot)
		st.LocalWorkDir = strings.TrimSpace(localCfg.WorkDir)
		st.LocalExtractOutput = strings.TrimSpace(localCfg.ExtractOutput)
	}

	var circ struct {
		UntilUnix int64  `json:"until_unix"`
		Code      string `json:"code"`
	}
	if ok, _ := queryKVJSON(ctx, db, "p115_circuit_state", &circ); ok && circ.UntilUnix > time.Now().Unix() {
		st.CircuitOpen = true
		st.CircuitCode = circ.Code
		st.CircuitUntilUnix = circ.UntilUnix
		st.CircuitReopenAt = id.FormatUTC(time.Unix(circ.UntilUnix, 0))
	}

	activeTasks, lockedCIDs := queryActiveTasks(ctx, db)
	allTasks := queryAllTasks(ctx, db, 120)
	for i := range activeTasks {
		resolveTaskTarget(&activeTasks[i], st)
	}
	for i := range allTasks {
		resolveTaskTarget(&allTasks[i], st)
	}
	var recentDone []LoomTask
	for _, t := range allTasks {
		if t.Status == "done" {
			recentDone = append(recentDone, t)
			if len(recentDone) >= 20 {
				break
			}
		}
	}
	st.ActiveTasks = activeTasks
	st.ActiveTaskCount = len(activeTasks)
	st.ActiveLockedCIDs = lockedCIDs
	st.RecentCompleted = recentDone
	st.AllTasks = allTasks

	return st
}

func queryKVJSON(ctx context.Context, db *sql.DB, key string, dst any) (bool, error) {
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value_json FROM kv_settings WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, err
	}
	return true, nil
}

func queryActiveTasks(ctx context.Context, db *sql.DB) ([]LoomTask, []string) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, kind, title, status, stage, detail, target_cid, created_at, updated_at
		FROM tasks
		WHERE status IN ('queued', 'running', 'paused')
		ORDER BY updated_at DESC LIMIT 100`)
	if err != nil {
		return nil, nil
	}
	defer rows.Close()

	var tasks []LoomTask
	lockSet := make(map[string]bool)
	for rows.Next() {
		var t LoomTask
		if err := rows.Scan(&t.ID, &t.Kind, &t.Title, &t.Status, &t.Stage, &t.Detail, &t.TargetCID, &t.CreatedAt, &t.UpdatedAt); err != nil {
			continue
		}
		tasks = append(tasks, t)
		cid := strings.TrimSpace(t.TargetCID)
		if cid != "" && cid != "0" {
			lockSet[cid] = true
		}
	}
	locked := make([]string, 0, len(lockSet))
	for cid := range lockSet {
		locked = append(locked, cid)
	}
	sort.Strings(locked)
	return tasks, locked
}

func queryAllTasks(ctx context.Context, db *sql.DB, limit int) []LoomTask {
	if limit <= 0 {
		limit = 120
	}
	rows, err := db.QueryContext(ctx, `
		SELECT id, kind, title, status, stage, detail, target_cid, created_at, updated_at
		FROM tasks
		ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []LoomTask
	for rows.Next() {
		var t LoomTask
		if err := rows.Scan(&t.ID, &t.Kind, &t.Title, &t.Status, &t.Stage, &t.Detail, &t.TargetCID, &t.CreatedAt, &t.UpdatedAt); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out
}

// resolveTaskTarget infers the concrete sortable backend (local or p115) and path/CID for a Loom task.
func resolveTaskTarget(t *LoomTask, st State) {
	// 1. Check for local extract output embedded in detail (e.g. "输出：extract:/2026-12-10/foo · 交接清单：...").
	if rawOut := extractDetailOutputRef(t.Detail); rawOut != "" {
		if resolved := resolveLocalAliasPath(rawOut, st); resolved != "" {
			t.ResolvedBackend = "local"
			t.ResolvedRef = resolved
			t.ResolvedLabel = resolved
			return
		}
	}
	// 2. Check explicit 115 target_cid.
	cid := strings.TrimSpace(t.TargetCID)
	if cid != "" && cid != "0" {
		t.ResolvedBackend = "p115"
		t.ResolvedRef = cid
		if cid == st.ExtractOutputCID && st.ExtractOutputName != "" {
			t.ResolvedLabel = "115: " + st.ExtractOutputName
		} else if cid == st.CloudRootCID && st.CloudRootName != "" {
			t.ResolvedLabel = "115: " + st.CloudRootName
		} else if cid == st.OfflineCID && st.OfflineName != "" {
			t.ResolvedLabel = "115: " + st.OfflineName
		} else {
			t.ResolvedLabel = "115 CID " + cid
		}
		return
	}
	// 3. Fallback by task kind to Loom's configured output locations.
	if t.Kind == "extract" {
		if strings.Contains(t.Detail, "本地") || t.Stage == "local_extract" {
			if st.LocalExtractOutput != "" {
				t.ResolvedBackend = "local"
				t.ResolvedRef = st.LocalExtractOutput
				t.ResolvedLabel = st.LocalExtractOutput
				return
			}
		}
		if st.ExtractOutputCID != "" && st.ExtractOutputCID != "0" {
			t.ResolvedBackend = "p115"
			t.ResolvedRef = st.ExtractOutputCID
			name := st.ExtractOutputName
			if name == "" {
				name = "Loom 解压输出"
			}
			t.ResolvedLabel = "115: " + name
			return
		}
		if st.LocalExtractOutput != "" {
			t.ResolvedBackend = "local"
			t.ResolvedRef = st.LocalExtractOutput
			t.ResolvedLabel = st.LocalExtractOutput
			return
		}
	} else {
		if st.OfflineCID != "" && st.OfflineCID != "0" {
			t.ResolvedBackend = "p115"
			t.ResolvedRef = st.OfflineCID
			name := st.OfflineName
			if name == "" {
				name = "离线下载"
			}
			t.ResolvedLabel = "115: " + name
			return
		}
		if st.CloudRootCID != "" && st.CloudRootCID != "0" {
			t.ResolvedBackend = "p115"
			t.ResolvedRef = st.CloudRootCID
			t.ResolvedLabel = "115: " + st.CloudRootName
			return
		}
	}
}

func extractDetailOutputRef(detail string) string {
	for _, marker := range []string{"输出：", "输出:", "output:"} {
		idx := strings.Index(detail, marker)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(detail[idx+len(marker):])
		// The alias ref is followed by " · 交接清单：...", a "；<原包去留说明>"
		// suffix, or a newline in Loom's detail format. Split only on those
		// structural separators — splitting on commas/brackets corrupts
		// refs whose path happens to contain them.
		for _, sep := range []string{" · ", "；", "\n", "\r"} {
			if sIdx := strings.Index(rest, sep); sIdx >= 0 {
				rest = rest[:sIdx]
			}
		}
		rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "。"))
		if rest != "" {
			return rest
		}
	}
	return ""
}

func resolveLocalAliasPath(ref string, st State) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	aliases := []struct {
		prefix string
		root   string
	}{
		{"extract:/", st.LocalExtractOutput},
		{"extract:", st.LocalExtractOutput},
		{"work:/", st.LocalWorkDir},
		{"work:", st.LocalWorkDir},
		{"media:/", st.LocalMediaRoot},
		{"media:", st.LocalMediaRoot},
	}
	for _, a := range aliases {
		if strings.HasPrefix(ref, a.prefix) {
			if strings.TrimSpace(a.root) == "" {
				return ""
			}
			rel := strings.TrimPrefix(ref[len(a.prefix):], "/")
			if rel == "" {
				return filepath.Clean(a.root)
			}
			return filepath.Join(a.root, filepath.FromSlash(rel))
		}
	}
	if strings.HasPrefix(ref, "/") || (len(ref) >= 3 && ref[1] == ':' && (ref[2] == '\\' || ref[2] == '/')) {
		return filepath.Clean(ref)
	}
	return ""
}

func loadLoomAEAD(keyPath, overrideHex string) (cipher.AEAD, error) {
	var hexStr string
	if strings.TrimSpace(overrideHex) != "" {
		hexStr = strings.TrimSpace(overrideHex)
	} else {
		data, err := os.ReadFile(keyPath)
		if err != nil {
			return nil, fmt.Errorf("读取 Loom secret.key 失败: %w", err)
		}
		hexStr = strings.TrimSpace(string(data))
	}
	raw, err := hex.DecodeString(hexStr)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("Loom secret.key 格式无效（需为 64 位十六进制）")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func openAESGCM(aead cipher.AEAD, encoded string) (string, error) {
	if aead == nil {
		return "", errors.New("sealer unavailable")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return "", err
	}
	ns := aead.NonceSize()
	if len(data) < ns {
		return "", errors.New("ciphertext too short")
	}
	pt, err := aead.Open(nil, data[:ns], data[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}
