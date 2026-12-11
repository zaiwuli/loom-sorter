package handoff

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

const ExpectedSchemaMajor = "loom.handoff/v1"

// Manifest mirrors Loom's loom.handoff/v1 contract (§4.4.3).
type Manifest struct {
	Schema         string               `json:"schema"`
	ManifestID     string               `json:"manifest_id"`
	Supersedes     *string              `json:"supersedes"`
	CreatedAt      string               `json:"created_at"`
	LoomVersion    string               `json:"loom_version"`
	TaskID         string               `json:"task_id"`
	Trigger        string               `json:"trigger"`
	Backend        string               `json:"backend"` // local | p115
	Source         ManifestSource       `json:"source"`
	Output         ManifestOutput       `json:"output"`
	Summary        ManifestSummary      `json:"summary"`
	Renamed        []ManifestRenamed    `json:"renamed"`
	OriginalAction string               `json:"original_action"`
	Status         string               `json:"status"`
}

// ManifestRenamed mirrors one encoding-rename entry emitted by Loom local extracts.
type ManifestRenamed struct {
	FromHash string `json:"from_hash"`
	To       string `json:"to"`
}

type ManifestSource struct {
	Name       string `json:"name"`
	Volumes    int    `json:"volumes"`
	TotalBytes int64  `json:"total_bytes"`
	Route      string `json:"route"`
}

type ManifestOutput struct {
	Ref         string  `json:"ref"`
	CID         *string `json:"cid"`
	DateDir     string  `json:"date_dir,omitempty"`
	RootDirName string  `json:"root_dir_name,omitempty"`
	Encoding    string  `json:"encoding,omitempty"`
}

type ManifestSummary struct {
	FileCount      int   `json:"file_count"`
	DirCount       int   `json:"dir_count"`
	TotalBytes     int64 `json:"total_bytes"`
	NestedArchives int   `json:"nested_archives"`
}

// LoomStatus mirrors GET /api/v1/handoff/status (§4.4.4).
type LoomStatus struct {
	P115 struct {
		Circuit           string   `json:"circuit"`
		ReopenAt          *string  `json:"reopen_at"`
		ActiveOfflineCIDs []string `json:"active_offline_cids"`
		Budget            struct {
			HourUsed  int `json:"hour_used"`
			HourLimit int `json:"hour_limit"`
			DayUsed   int `json:"day_used"`
			DayLimit  int `json:"day_limit"`
		} `json:"budget"`
	} `json:"p115"`
	Extract struct {
		Active int `json:"active"`
		Queued int `json:"queued"`
	} `json:"extract"`
}

// Config configures how Sorter connects to Loom's Handoff channel.
type Config struct {
	Enabled       bool   `json:"enabled"`
	HandoffDir    string `json:"handoff_dir"`
	LoomURL       string `json:"loom_url"`
	LoomTokenEnc  string `json:"loom_token_sealed,omitempty"`
	WebhookSecEnc string `json:"webhook_secret_sealed,omitempty"`
	MediaRoot     string `json:"media_root"`
	WorkDir       string `json:"work_dir"`
	PollMinutes   int    `json:"poll_minutes"` // default 10 (H-07)
}

// Consumer reads Loom Handoff v1 manifests and risk status.
type Consumer struct {
	Store      *storage.Store
	HTTPClient *http.Client
	GetConfig  func() Config
}

func NewConsumer(store *storage.Store, getCfg func() Config) *Consumer {
	return &Consumer{
		Store:      store,
		HTTPClient: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		GetConfig:  getCfg,
	}
}

// ValidateManifest enforces H-04: reject unknown schema major version, require status=ready and valid manifest_id.
func ValidateManifest(m Manifest) error {
	if m.Schema != ExpectedSchemaMajor {
		return fmt.Errorf("UNSUPPORTED_HANDOFF_SCHEMA: %q (expected %s)", m.Schema, ExpectedSchemaMajor)
	}
	if strings.TrimSpace(m.ManifestID) == "" {
		return errors.New("MISSING_MANIFEST_ID")
	}
	if m.Status != "ready" {
		return fmt.Errorf("INVALID_MANIFEST_STATUS: %q", m.Status)
	}
	if m.Backend != "local" && m.Backend != "p115" {
		return fmt.Errorf("INVALID_MANIFEST_BACKEND: %q", m.Backend)
	}
	return nil
}

// ResolveLocalRef expands Loom's root-aliased ref (e.g. "media:/解压输出/a") into an actual local path without leaking host paths.
func ResolveLocalRef(ref, mediaRoot, workDir string) (string, error) {
	ref = strings.TrimSpace(ref)
	joinUnder := func(root string) (string, error) {
		if strings.TrimSpace(root) == "" {
			return "", errors.New("HANDOFF_REF_ROOT_NOT_CONFIGURED")
		}
		rel := ref[strings.Index(ref, ":")+1:]
		rel = strings.TrimPrefix(rel, "/")
		if strings.Contains(rel, "..") {
			return "", errors.New("INVALID_HANDOFF_REF")
		}
		return filepath.Join(root, filepath.FromSlash(rel)), nil
	}
	if strings.HasPrefix(ref, "media:/") || ref == "media:" {
		return joinUnder(mediaRoot)
	}
	if strings.HasPrefix(ref, "work:/") || ref == "work:" {
		return joinUnder(workDir)
	}
	return "", fmt.Errorf("UNSUPPORTED_LOCAL_REF: %s", ref)
}

// VerifyLocalSummary enforces H-02: checks that output path exists and matches summary file_count & total_bytes.
func VerifyLocalSummary(localPath string, sum ManifestSummary) (bool, string) {
	info, err := os.Stat(localPath)
	if err != nil {
		return false, "output path missing: " + err.Error()
	}
	if !info.IsDir() {
		if sum.FileCount == 1 && info.Size() == sum.TotalBytes {
			return true, ""
		}
		return false, fmt.Sprintf("single file mismatch: size=%d want=%d", info.Size(), sum.TotalBytes)
	}
	files := 0
	var bytes int64
	_ = filepath.WalkDir(localPath, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			files++
			bytes += fi.Size()
		}
		return nil
	})
	if sum.FileCount > 0 && files != sum.FileCount {
		return false, fmt.Sprintf("file_count mismatch: got=%d want=%d", files, sum.FileCount)
	}
	if sum.TotalBytes > 0 && bytes != sum.TotalBytes {
		return false, fmt.Sprintf("total_bytes mismatch: got=%d want=%d", bytes, sum.TotalBytes)
	}
	return true, ""
}

const handoffCursorKey = "handoff_cursor"

// PollPendingManifests discovers unconsumed manifests from either local HandoffDir
// or Loom HTTP Handoff API. A persisted cursor (highest manifest_id whose whole
// prefix is terminal) lets polls resume instead of re-reading everything;
// retryable rows (error/stale/queued) are re-offered from the local DB via
// their stored ManifestJS regardless of cursor position, so transient failures
// are retried on a later poll instead of being lost forever. force=true
// (manual poll) bypasses per-manifest retry backoff.
//
// Cursor safety: the cursor only advances when every configured source
// enumerated completely this poll. Unreadable/unparseable files and API
// failures act as blockers, so a manifest missing from one poll's discovery
// set can never be jumped over and lost.
func (c *Consumer) PollPendingManifests(ctx context.Context, force bool) ([]Manifest, error) {
	cfg := c.GetConfig()
	var discovered []Manifest
	nowUnix := time.Now().Unix()

	cursor := ""
	_, _ = c.Store.GetJSON(handoffCursorKey, &cursor)

	enumComplete := true
	blockers := map[string]bool{}

	// 1. Local shared HandoffDir (same-host deployment)
	if strings.TrimSpace(cfg.HandoffDir) != "" {
		entries, err := os.ReadDir(cfg.HandoffDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			enumComplete = false
		}
		if err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
					id := strings.TrimSuffix(e.Name(), ".json")
					if cursor != "" && id <= cursor {
						continue
					}
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				id := strings.TrimSuffix(name, ".json")
				raw, err := os.ReadFile(filepath.Join(cfg.HandoffDir, name))
				if err != nil {
					blockers[id] = true
					enumComplete = false
					continue
				}
				var m Manifest
				if err := json.Unmarshal(raw, &m); err != nil {
					blockers[id] = true
					enumComplete = false
					continue
				}
				discovered = append(discovered, m)
			}
		}
	}

	// 2. Remote Loom Handoff API (cross-host or supplemental reconciliation)
	if strings.TrimSpace(cfg.LoomURL) != "" {
		apiItems, err := c.fetchManifestsAPI(ctx, cfg, cursor)
		if err != nil {
			enumComplete = false
		} else {
			discovered = append(discovered, apiItems...)
		}
	}

	// 3. Retryable DB rows (error/stale/queued) re-offered from stored ManifestJS,
	// honoring exponential backoff unless forced.
	if recs, err := c.Store.ListHandoffRetryable(500); err == nil {
		for _, rec := range recs {
			if !force && rec.NextRetryUnix > nowUnix {
				continue
			}
			var m Manifest
			if err := json.Unmarshal([]byte(rec.ManifestJS), &m); err == nil && m.ManifestID != "" {
				discovered = append(discovered, m)
			}
		}
	} else {
		enumComplete = false
	}

	// Advance cursor over the longest terminal prefix among newly discovered ids,
	// stopping at unreadable files and never advancing on incomplete enumeration.
	if enumComplete {
		idsSet := map[string]bool{}
		var ids []string
		for _, m := range discovered {
			if m.ManifestID != "" && !idsSet[m.ManifestID] {
				idsSet[m.ManifestID] = true
				ids = append(ids, m.ManifestID)
			}
		}
		for id := range blockers {
			if !idsSet[id] {
				idsSet[id] = true
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		newCursor := cursor
		for _, id := range ids {
			if id <= newCursor {
				continue
			}
			if blockers[id] {
				break
			}
			st, exists := c.Store.HandoffConsumedStatus(id)
			if exists && storage.IsTerminalHandoffStatus(st) {
				newCursor = id
				continue
			}
			break
		}
		if newCursor != cursor {
			_ = c.Store.SetJSON(handoffCursorKey, newCursor)
		}
	}

	seen := map[string]bool{}
	var pending []Manifest
	for _, m := range discovered {
		if m.ManifestID == "" || seen[m.ManifestID] {
			continue
		}
		seen[m.ManifestID] = true
		if st, exists := c.Store.HandoffConsumedStatus(m.ManifestID); exists && storage.IsTerminalHandoffStatus(st) {
			continue
		}
		pending = append(pending, m)
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i].ManifestID < pending[j].ManifestID })
	return pending, nil
}

func (c *Consumer) attachLoomAuth(req *http.Request, cfg Config) {
	if tok, err := c.Store.Unseal(cfg.LoomTokenEnc); err == nil && tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
		return
	}
	var linkCfg struct {
		SecretSealed string `json:"secret_sealed"`
	}
	if ok, _ := c.Store.GetJSON("loom_link_config", &linkCfg); ok && linkCfg.SecretSealed != "" {
		if sec, err := c.Store.Unseal(linkCfg.SecretSealed); err == nil && strings.TrimSpace(sec) != "" {
			req.Header.Set("X-Link-Secret", strings.TrimSpace(sec))
		}
	}
}

func (c *Consumer) fetchManifestsAPI(ctx context.Context, cfg Config, after string) ([]Manifest, error) {
	base := strings.TrimRight(cfg.LoomURL, "/") + "/api/v1/handoff/manifests?limit=100"
	var all []Manifest
	cursor := after
	seen := make(map[string]bool)
	for page := 0; page < 50; page++ {
		u := base
		if cursor != "" {
			u += "&after=" + cursor
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		c.attachLoomAuth(req, cfg)
		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("loom handoff api status %d", resp.StatusCode)
		}
		if readErr != nil {
			return nil, readErr
		}
		var payload struct {
			Items []Manifest `json:"items"`
			Next  string     `json:"next"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, err
		}
		for _, m := range payload.Items {
			if m.ManifestID != "" && !seen[m.ManifestID] {
				seen[m.ManifestID] = true
				all = append(all, m)
			}
		}
		nextCursor := strings.TrimSpace(payload.Next)
		if nextCursor == "" || nextCursor == cursor || len(payload.Items) == 0 {
			break
		}
		cursor = nextCursor
	}
	return all, nil
}

// FetchLoomStatus queries GET /api/v1/handoff/status for H-05 coordination.
func (c *Consumer) FetchLoomStatus(ctx context.Context) (*LoomStatus, error) {
	cfg := c.GetConfig()
	if strings.TrimSpace(cfg.LoomURL) == "" {
		return nil, nil
	}
	u := strings.TrimRight(cfg.LoomURL, "/") + "/api/v1/handoff/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	c.attachLoomAuth(req, cfg)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loom status http %d", resp.StatusCode)
	}
	var st LoomStatus
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// LoomP115Status mirrors Loom's GET /api/v1/link/p115/status flat shape.
type LoomP115Status struct {
	Connected   bool    `json:"connected"`
	CircuitOpen bool    `json:"circuit_open"`
	Circuit     string  `json:"circuit"`
	CircuitCode string  `json:"circuit_code,omitempty"`
	ReopenAt    *string `json:"reopen_at,omitempty"`
	HourUsed    int     `json:"hour_used"`
	HourLimit   int     `json:"hour_limit"`
	DayUsed     int     `json:"day_used"`
	DayLimit    int     `json:"day_limit"`
}

// FetchLoomP115Status queries Loom's hosted-p115 status endpoint using the
// pairing secret from loom_link_config (falling back to the env token path in
// attachLoomAuth). baseURL is the configured loom_url.
func (c *Consumer) FetchLoomP115Status(ctx context.Context, baseURL, secret string) (*LoomP115Status, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, errors.New("loom_url not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/link/p115/status", nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(secret) != "" {
		req.Header.Set("X-Link-Secret", strings.TrimSpace(secret))
	} else {
		c.attachLoomAuth(req, c.GetConfig())
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loom p115 status http %d", resp.StatusCode)
	}
	var st LoomP115Status
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&st); err != nil {
		return nil, err
	}
	return &st, nil
}

// VerifyWebhookSecret enforces H-06 constant-time X-Webhook-Secret verification.
func (c *Consumer) VerifyWebhookSecret(provided string) bool {
	cfg := c.GetConfig()
	if cfg.WebhookSecEnc == "" {
		return false
	}
	expected, err := c.Store.Unseal(cfg.WebhookSecEnc)
	if err != nil || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}
