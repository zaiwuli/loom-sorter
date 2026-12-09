package p115

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type AdapterError struct {
	Code       string
	Uncertain  bool
	RemoteCode string
	Step       string
}

func (e *AdapterError) Error() string {
	if e.Step != "" && e.RemoteCode != "" {
		return fmt.Sprintf("%s (%s, remote=%s)", e.Code, e.Step, e.RemoteCode)
	}
	if e.RemoteCode != "" {
		return fmt.Sprintf("%s (remote=%s)", e.Code, e.RemoteCode)
	}
	if e.Step != "" {
		return fmt.Sprintf("%s (%s)", e.Code, e.Step)
	}
	return e.Code
}

type CloudFile struct {
	FID      string `json:"fid"`
	CID      string `json:"cid"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Pickcode string `json:"pickcode"`
	IsDir    bool   `json:"is_dir"`
	SHA1     string `json:"sha1"`
	ModTime  int64  `json:"mod_time,omitempty"`
}

type FilePage struct {
	Files       []CloudFile
	NextOffset  *int
	Breadcrumbs []PathSegment
}

type DownloadInfo struct {
	URL     string
	Headers map[string]string
	SHA1    string
}

// Governor enforces circuit breaking and hourly/daily request budgets to protect the 115 account.
type Governor struct {
	mu           sync.Mutex
	circuitUntil time.Time
	circuitCode  string
	hourlyLimit  int
	dailyLimit   int
	hourBucket   int64
	hourCount    int
	dayBucket    int64
	dayCount     int
	totalCalls   int64
	totalErrors  int64
	onCircuit    func(until time.Time, code string)
}

type GovernorStatus struct {
	Circuit     string     `json:"circuit"` // closed | open
	CircuitCode string     `json:"circuit_code,omitempty"`
	ReopenAt    *time.Time `json:"reopen_at,omitempty"`
	HourUsed    int        `json:"hour_used"`
	HourLimit   int        `json:"hour_limit"`
	DayUsed     int        `json:"day_used"`
	DayLimit    int        `json:"day_limit"`
	TotalCalls  int64      `json:"total_calls"`
	TotalErrors int64      `json:"total_errors"`
}

func NewGovernor(hourlyLimit int) *Governor {
	if hourlyLimit <= 0 {
		hourlyLimit = 200
	}
	dailyLimit := hourlyLimit * 6
	if dailyLimit < 1200 {
		dailyLimit = 1200
	}
	return NewGovernorWithLimits(hourlyLimit, dailyLimit)
}

func NewGovernorWithLimits(hourlyLimit, dailyLimit int) *Governor {
	if hourlyLimit <= 0 {
		hourlyLimit = 200
	}
	if dailyLimit <= 0 {
		dailyLimit = 1200
	}
	return &Governor{hourlyLimit: hourlyLimit, dailyLimit: dailyLimit}
}

func (g *Governor) Status(now time.Time) GovernorStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := GovernorStatus{
		Circuit:     "closed",
		HourLimit:   g.hourlyLimit,
		DayLimit:    g.dailyLimit,
		TotalCalls:  g.totalCalls,
		TotalErrors: g.totalErrors,
	}
	if now.Unix()/3600 == g.hourBucket {
		st.HourUsed = g.hourCount
	}
	if now.Unix()/86400 == g.dayBucket {
		st.DayUsed = g.dayCount
	}
	if now.Before(g.circuitUntil) {
		st.Circuit = "open"
		st.CircuitCode = g.circuitCode
		t := g.circuitUntil.UTC()
		st.ReopenAt = &t
	}
	return st
}

func (g *Governor) SetOnCircuit(fn func(until time.Time, code string)) {
	g.mu.Lock()
	g.onCircuit = fn
	g.mu.Unlock()
}

func (g *Governor) RestoreCircuit(until time.Time, code string) {
	g.mu.Lock()
	if until.After(g.circuitUntil) {
		g.circuitUntil = until
		g.circuitCode = code
	}
	g.mu.Unlock()
}

func (g *Governor) Before(now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.circuitUntil) {
		return &AdapterError{Code: "REMOTE_CIRCUIT_OPEN", Step: g.circuitCode}
	}
	bucket := now.Unix() / 3600
	if bucket != g.hourBucket {
		g.hourBucket = bucket
		g.hourCount = 0
	}
	day := now.Unix() / 86400
	if day != g.dayBucket {
		g.dayBucket = day
		g.dayCount = 0
	}
	if g.hourCount >= g.hourlyLimit || (g.dailyLimit > 0 && g.dayCount >= g.dailyLimit) {
		return &AdapterError{Code: "REQUEST_BUDGET_EXCEEDED"}
	}
	g.hourCount++
	g.dayCount++
	g.totalCalls++
	return nil
}

func (g *Governor) Failure(code string, now time.Time) {
	g.mu.Lock()
	g.totalErrors++
	var until time.Time
	switch code {
	case "AUTH_OR_CHALLENGE_REQUIRED":
		until = now.Add(45 * time.Minute)
		g.circuitUntil = until
		g.circuitCode = code
	case "REMOTE_RATE_LIMIT":
		until = now.Add(10 * time.Minute)
		g.circuitUntil = until
		g.circuitCode = code
	}
	cb := g.onCircuit
	g.mu.Unlock()
	if !until.IsZero() && cb != nil {
		cb(until, code)
	}
}

// IsFatalRiskError reports whether err indicates an active 115 risk-control circuit, auth challenge,
// rate limit, or budget exhaustion where callers MUST immediately break out of batch loops.
func IsFatalRiskError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrCooldownActive) {
		return true
	}
	var aErr *AdapterError
	if errors.As(err, &aErr) {
		switch aErr.Code {
		case "REMOTE_CIRCUIT_OPEN", "AUTH_OR_CHALLENGE_REQUIRED", "REMOTE_RATE_LIMIT", "REQUEST_BUDGET_EXCEEDED":
			return true
		}
	}
	return false
}

func (g *Governor) CircuitErr(now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.circuitUntil) {
		return &AdapterError{Code: "REMOTE_CIRCUIT_OPEN", Step: g.circuitCode}
	}
	return nil
}

func (g *Governor) ResetCircuit() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.circuitUntil = time.Time{}
	g.circuitCode = ""
}

type cachedFilePage struct {
	page FilePage
	at   time.Time
}

type cachedPath struct {
	parts []string
	at    time.Time
}

const (
	dirCacheTTL    = 60 * time.Second
	pathCacheTTL   = 10 * time.Minute
	maxCacheBucket = 256
)

type Client struct {
	cookie     string
	userAgent  string
	httpClient *http.Client
	gov        *Governor
	onCooldown  func(time.Duration)

	// Overridable base URLs for deterministic contract tests.
	webAPIBase  string
	natsortBase string
	proAPIBase  string
	lifeAPIBase string

	reqMu       sync.Mutex
	writeMu     sync.Mutex // strict single-flight lock for mutating 115 writes
	nextReqAt   time.Time
	minInterval time.Duration

	folderMu sync.Mutex

	cacheMu     sync.Mutex
	dirCache    map[string]cachedFilePage // "cid:offset" -> page
	pathCache   map[string]cachedPath
	natsortCIDs map[string]time.Time // "cid" -> expiry
}

func NewClient(cookie string, gov *Governor) (*Client, error) {
	cookie = strings.TrimSpace(cookie)
	if cookie == "" {
		return nil, errors.New("COOKIE_REQUIRED")
	}
	if gov == nil {
		gov = NewGovernor(0)
	}
	directTransport := http.DefaultTransport.(*http.Transport).Clone()
	directTransport.Proxy = nil // 115 API always connects directly (proxy is scoped strictly to Git)
	return &Client{
		cookie:    cookie,
		userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		httpClient: &http.Client{
			Timeout:   45 * time.Second,
			Transport: directTransport,
		},
		gov:         gov,
		webAPIBase:  "https://webapi.115.com",
		natsortBase: "https://aps.115.com",
		proAPIBase:  "https://proapi.115.com",
		lifeAPIBase: "https://lifebehavior.115.com",
		minInterval: 1500 * time.Millisecond,
		dirCache:    make(map[string]cachedFilePage),
		pathCache:   make(map[string]cachedPath),
	}, nil
}

func (c *Client) SetOnCooldown(fn func(time.Duration)) {
	c.onCooldown = fn
}

func (c *Client) InvalidateDirCache(cids ...string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if len(cids) == 0 {
		clear(c.dirCache)
		clear(c.pathCache)
		return
	}
	for _, cid := range cids {
		if cid == "" {
			continue
		}
		prefix := cid + ":"
		for k := range c.dirCache {
			if strings.HasPrefix(k, prefix) {
				delete(c.dirCache, k)
			}
		}
		delete(c.pathCache, cid)
	}
}

func (c *Client) doJSON(ctx context.Context, method, rawURL string, form url.Values, mutation bool) (map[string]any, error) {
	parsed, _, err := c.doJSONWithCookies(ctx, method, rawURL, form, mutation)
	return parsed, err
}

func (c *Client) doJSONWithCookies(ctx context.Context, method, rawURL string, form url.Values, mutation bool) (map[string]any, []*http.Cookie, error) {
	if mutation {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
	}
	if err := c.gov.Before(time.Now()); err != nil {
		return nil, nil, err
	}
	c.reqMu.Lock()
	now := time.Now()
	if err := c.gov.CircuitErr(now); err != nil {
		c.reqMu.Unlock()
		return nil, nil, err
	}
	slot := now
	if c.nextReqAt.After(slot) {
		slot = c.nextReqAt
	}
	wait := slot.Sub(now)
	jitter := time.Duration(0)
	if c.minInterval >= 500*time.Millisecond {
		jitter = time.Duration(rand.IntN(450)) * time.Millisecond
	}
	c.nextReqAt = slot.Add(c.minInterval + jitter)
	c.reqMu.Unlock()

	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return nil, nil, err
	}

	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bodyReader)
	if err != nil {
		return nil, nil, &AdapterError{Code: "REQUEST_BUILD_FAILED"}
	}
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Referer", "https://115.com/")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, err
		}
		c.gov.Failure("REMOTE_UNAVAILABLE", time.Now())
		// Never include raw HTTP error text which could embed signed URLs or tokens.
		return nil, nil, &AdapterError{Code: "REMOTE_UNAVAILABLE", Uncertain: mutation}
	}
	defer resp.Body.Close()
	respCookies := resp.Cookies()

	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusForbidden {
		c.gov.Failure("AUTH_OR_CHALLENGE_REQUIRED", time.Now())
		if c.onCooldown != nil {
			c.onCooldown(45 * time.Minute)
		}
		return nil, nil, &AdapterError{Code: "AUTH_OR_CHALLENGE_REQUIRED", RemoteCode: strconv.Itoa(resp.StatusCode)}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		c.gov.Failure("REMOTE_RATE_LIMIT", time.Now())
		if c.onCooldown != nil {
			c.onCooldown(10 * time.Minute)
		}
		return nil, nil, &AdapterError{Code: "REMOTE_RATE_LIMIT", RemoteCode: "429"}
	}

	limited := io.LimitReader(resp.Body, 4*1024*1024)
	raw, err := io.ReadAll(limited)
	if err != nil {
		c.gov.Failure("REMOTE_UNAVAILABLE", time.Now())
		return nil, nil, &AdapterError{Code: "REMOTE_UNAVAILABLE", Uncertain: mutation}
	}

	var parsed map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		low := strings.ToLower(string(raw[:min(len(raw), 512)]))
		if strings.Contains(low, "<html") || strings.Contains(low, "<!doctype") || strings.Contains(low, "captcha") || strings.Contains(low, "验证") {
			c.gov.Failure("AUTH_OR_CHALLENGE_REQUIRED", time.Now())
			if c.onCooldown != nil {
				c.onCooldown(45 * time.Minute)
			}
			return nil, nil, &AdapterError{Code: "AUTH_OR_CHALLENGE_REQUIRED", RemoteCode: "html_waf", Uncertain: mutation}
		}
		return nil, nil, &AdapterError{Code: "INVALID_REMOTE_RESPONSE", Uncertain: mutation}
	}
	if isStateFalse(parsed["state"]) {
		code := firstString(parsed, "errno", "errcode", "errNo", "code")
		msg := firstString(parsed, "message", "error", "msg")
		if len(msg) > 120 {
			msg = msg[:120]
		}
		switch code {
		case "99", "401", "911", "990001", "40101012", "40101017":
			c.gov.Failure("AUTH_OR_CHALLENGE_REQUIRED", time.Now())
			if c.onCooldown != nil {
				c.onCooldown(45 * time.Minute)
			}
			return nil, nil, &AdapterError{Code: "AUTH_OR_CHALLENGE_REQUIRED", RemoteCode: code, Step: msg}
		case "990009":
			// 115 returns 990009 when a previous async move/delete is still in progress ("操作尚未执行完成，请稍后再试").
			// Never trip the 30-minute auth circuit breaker for this transient busy state.
			return nil, nil, &AdapterError{Code: "REMOTE_BUSY", RemoteCode: code, Step: msg}
		case "429", "10001", "10008", "50038":
			c.gov.Failure("REMOTE_RATE_LIMIT", time.Now())
			if c.onCooldown != nil {
				c.onCooldown(10 * time.Minute)
			}
			return nil, nil, &AdapterError{Code: "REMOTE_RATE_LIMIT", RemoteCode: code, Step: msg}
		default:
			return nil, nil, &AdapterError{Code: "REMOTE_REJECTED", RemoteCode: code, Step: msg}
		}
	}
	return parsed, respCookies, nil
}

func isStateFalse(v any) bool {
	switch t := v.(type) {
	case bool:
		return !t
	case json.Number:
		return t.String() == "0"
	case float64:
		return t == 0
	case string:
		return strings.EqualFold(t, "false") || t == "0"
	default:
		return false
	}
}

func (c *Client) isNatsortCID(cid string) bool {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.natsortCIDs == nil {
		return false
	}
	if exp, ok := c.natsortCIDs[cid]; ok && time.Now().Before(exp) {
		return true
	}
	return false
}

func (c *Client) markNatsortCID(cid string) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.natsortCIDs == nil {
		c.natsortCIDs = make(map[string]time.Time)
	}
	if len(c.natsortCIDs) >= maxCacheBucket {
		clear(c.natsortCIDs)
	}
	c.natsortCIDs[cid] = time.Now().Add(30 * time.Minute)
}

func (c *Client) fetchFilesJSON(ctx context.Context, cid string, offset, limit int) (map[string]any, error) {
	q := url.Values{
		"aid":      {"1"},
		"cid":      {cid},
		"offset":   {strconv.Itoa(offset)},
		"show_dir": {"1"},
		"limit":    {strconv.Itoa(limit)},
		"cur":      {"1"},
		"format":   {"json"},
	}
	if c.isNatsortCID(cid) {
		q.Set("natsort", "1")
		return c.doJSON(ctx, http.MethodGet, c.natsortBase+"/natsort/files.php?"+q.Encode(), nil, false)
	}
	resp, err := c.doJSON(ctx, http.MethodGet, c.webAPIBase+"/files?"+q.Encode(), nil, false)
	if err != nil {
		var aErr *AdapterError
		if errors.As(err, &aErr) && aErr.RemoteCode == "20130827" {
			c.markNatsortCID(cid)
			q.Set("natsort", "1")
			return c.doJSON(ctx, http.MethodGet, c.natsortBase+"/natsort/files.php?"+q.Encode(), nil, false)
		}
		return nil, err
	}
	return resp, nil
}

func verifyCIDResponse(resp map[string]any, cid string) ([]string, error) {
	parts := extractBreadcrumb(resp["path"])
	if cid == "0" {
		if len(parts) == 0 {
			return []string{"0"}, nil
		}
		return parts, nil
	}
	if len(parts) > 0 && parts[len(parts)-1] == cid {
		return parts, nil
	}
	topCID := firstString(resp, "cid")
	if len(parts) == 0 && topCID == cid {
		return []string{"0", cid}, nil
	}
	got := topCID
	if len(parts) > 0 {
		got = parts[len(parts)-1]
	}
	if got == "" {
		got = "empty"
	}
	return nil, &AdapterError{Code: "CID_NOT_VERIFIED", Step: cid, RemoteCode: "got=" + got}
}

func (c *Client) Files(ctx context.Context, cid string, offset int) (FilePage, error) {
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return FilePage{}, err
	}
	cacheKey := cid + ":" + strconv.Itoa(offset)
	c.cacheMu.Lock()
	if c.dirCache != nil {
		if entry, ok := c.dirCache[cacheKey]; ok && time.Since(entry.at) < dirCacheTTL {
			out := FilePage{
				Files:       append([]CloudFile(nil), entry.page.Files...),
				NextOffset:  entry.page.NextOffset,
				Breadcrumbs: append([]PathSegment(nil), entry.page.Breadcrumbs...),
			}
			c.cacheMu.Unlock()
			return out, nil
		}
	}
	c.cacheMu.Unlock()

	resp, err := c.fetchFilesJSON(ctx, cid, offset, 1150)
	if err != nil {
		return FilePage{}, err
	}
	// Verify returned breadcrumb path ends with requested CID (prevents silent fallback to root).
	parts, err := verifyCIDResponse(resp, cid)
	if err != nil {
		return FilePage{}, err
	}
	rawList, ok := resp["data"].([]any)
	if !ok {
		return FilePage{}, &AdapterError{Code: "INVALID_FILE_LIST"}
	}
	files := make([]CloudFile, 0, len(rawList))
	for _, entry := range rawList {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		fid := firstString(m, "fid")
		dirCID := firstString(m, "cid")
		isDir := fid == ""
		id := fid
		if isDir {
			id = dirCID
		}
		modTime := asInt64(m["te"])
		if modTime <= 0 {
			modTime = asInt64(m["tp"])
		}
		files = append(files, CloudFile{
			FID:      id,
			CID:      cid,
			Name:     firstString(m, "n"),
			Size:     asInt64(m["s"]),
			Pickcode: firstString(m, "pc"),
			IsDir:    isDir,
			SHA1:     strings.ToLower(firstString(m, "sha", "sha1")),
			ModTime:  modTime,
		})
	}
	count := int(asInt64(resp["count"]))
	var nextOffset *int
	if len(rawList) > 0 && offset+len(rawList) < count {
		n := offset + len(rawList)
		nextOffset = &n
	}
	page := FilePage{Files: files, NextOffset: nextOffset, Breadcrumbs: extractBreadcrumbSegments(resp["path"])}

	now := time.Now()
	c.cacheMu.Lock()
	if c.dirCache == nil {
		c.dirCache = make(map[string]cachedFilePage)
	}
	if len(c.dirCache) >= maxCacheBucket {
		clear(c.dirCache)
	}
	c.dirCache[cacheKey] = cachedFilePage{
		page: FilePage{
			Files:       append([]CloudFile(nil), files...),
			NextOffset:  nextOffset,
			Breadcrumbs: append([]PathSegment(nil), page.Breadcrumbs...),
		},
		at: now,
	}
	if c.pathCache == nil {
		c.pathCache = make(map[string]cachedPath)
	}
	if len(c.pathCache) >= maxCacheBucket {
		clear(c.pathCache)
	}
	c.pathCache[cid] = cachedPath{parts: append([]string(nil), parts...), at: now}
	c.cacheMu.Unlock()

	return page, nil
}

// FilesRecursive lists all descendant files under cid across all sub-levels (show_dir=0, cur=0, limit=1150),
// returning up to 1150 files per HTTP request with each file's true parent directory CID preserved in CloudFile.CID.
func (c *Client) FilesRecursive(ctx context.Context, cid string, offset int) (FilePage, error) {
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return FilePage{}, err
	}
	q := url.Values{
		"aid":      {"1"},
		"cid":      {cid},
		"offset":   {strconv.Itoa(offset)},
		"show_dir": {"0"},
		"limit":    {"1150"},
		"cur":      {"0"},
		"o":        {"user_ptime"},
		"asc":      {"0"},
		"fc_mix":   {"0"},
		"format":   {"json"},
	}
	var resp map[string]any
	var err error
	if c.isNatsortCID(cid) {
		q.Set("natsort", "1")
		resp, err = c.doJSON(ctx, http.MethodGet, c.natsortBase+"/natsort/files.php?"+q.Encode(), nil, false)
	} else {
		resp, err = c.doJSON(ctx, http.MethodGet, c.webAPIBase+"/files?"+q.Encode(), nil, false)
		if err != nil {
			var aErr *AdapterError
			if errors.As(err, &aErr) && aErr.RemoteCode == "20130827" {
				c.markNatsortCID(cid)
				q.Set("natsort", "1")
				resp, err = c.doJSON(ctx, http.MethodGet, c.natsortBase+"/natsort/files.php?"+q.Encode(), nil, false)
			}
		}
	}
	if err != nil {
		return FilePage{}, err
	}
	if _, err := verifyCIDResponse(resp, cid); err != nil {
		return FilePage{}, err
	}
	rawList, ok := resp["data"].([]any)
	if !ok {
		return FilePage{}, &AdapterError{Code: "INVALID_FILE_LIST"}
	}
	files := make([]CloudFile, 0, len(rawList))
	for _, entry := range rawList {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		fid := firstString(m, "fid")
		if fid == "" {
			continue // skip any directory entry
		}
		parentCID := firstString(m, "cid")
		if parentCID == "" {
			parentCID = cid
		}
		modTime := asInt64(m["te"])
		if modTime <= 0 {
			modTime = asInt64(m["tp"])
		}
		files = append(files, CloudFile{
			FID:      fid,
			CID:      parentCID,
			Name:     firstString(m, "n"),
			Size:     asInt64(m["s"]),
			Pickcode: firstString(m, "pc"),
			IsDir:    false,
			SHA1:     strings.ToLower(firstString(m, "sha", "sha1")),
			ModTime:  modTime,
		})
	}
	count := int(asInt64(resp["count"]))
	var nextOffset *int
	if len(rawList) > 0 && offset+len(rawList) < count {
		n := offset + len(rawList)
		nextOffset = &n
	}
	return FilePage{Files: files, NextOffset: nextOffset}, nil
}

// SearchFolderItem represents a single descendant directory returned by 115 /files/search (fc=1).
type SearchFolderItem struct {
	CID       string
	ParentCID string
	Name      string
}

// SearchFolderPage holds one page of folder search results.
type SearchFolderPage struct {
	Folders    []SearchFolderItem
	TotalCount int
	NextOffset *int
}

// SearchFolders lists descendant folders under cid in bulk via /files/search (fc=1, folders only).
// A single request can return up to 10,000 folders with each folder's own CID and parent PID,
// avoiding hundreds of per-directory /files round-trips.
func (c *Client) SearchFolders(ctx context.Context, cid string, offset, limit int) (SearchFolderPage, error) {
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return SearchFolderPage{}, err
	}
	if limit <= 0 || limit > 10000 {
		limit = 10000
	}
	q := url.Values{
		"aid":          {"1"},
		"cid":          {cid},
		"search_value": {""},
		"fc":           {"1"},
		"offset":       {strconv.Itoa(offset)},
		"limit":        {strconv.Itoa(limit)},
		"format":       {"json"},
	}
	resp, err := c.doJSON(ctx, http.MethodGet, c.webAPIBase+"/files/search?"+q.Encode(), nil, false)
	if err != nil {
		return SearchFolderPage{}, err
	}
	rawList, ok := resp["data"].([]any)
	if !ok {
		return SearchFolderPage{}, &AdapterError{Code: "INVALID_SEARCH_LIST"}
	}
	folders := make([]SearchFolderItem, 0, len(rawList))
	for _, entry := range rawList {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		// fc=1 should only return folders, but skip any file entry defensively.
		if firstString(m, "fid") != "" {
			continue
		}
		dirCID := firstString(m, "cid", "id", "category_id")
		parentCID := firstString(m, "pid", "parent_id")
		name := firstString(m, "n", "name")
		if dirCID == "" || name == "" {
			continue
		}
		folders = append(folders, SearchFolderItem{
			CID:       dirCID,
			ParentCID: parentCID,
			Name:      name,
		})
	}
	count := int(asInt64(resp["count"]))
	if count <= 0 {
		count = int(asInt64(resp["folder_total"]))
	}
	var nextOffset *int
	if len(rawList) > 0 && offset+len(rawList) < count {
		n := offset + len(rawList)
		nextOffset = &n
	}
	return SearchFolderPage{
		Folders:    folders,
		TotalCount: count,
		NextOffset: nextOffset,
	}, nil
}

func (c *Client) DirectoryPath(ctx context.Context, cid string) ([]string, error) {
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return nil, err
	}
	c.cacheMu.Lock()
	if c.pathCache != nil {
		if entry, ok := c.pathCache[cid]; ok && time.Since(entry.at) < pathCacheTTL {
			out := append([]string(nil), entry.parts...)
			c.cacheMu.Unlock()
			return out, nil
		}
	}
	c.cacheMu.Unlock()

	resp, err := c.fetchFilesJSON(ctx, cid, 0, 1)
	if err != nil {
		return nil, err
	}
	parts, err := verifyCIDResponse(resp, cid)
	if err != nil {
		return nil, err
	}
	c.cacheMu.Lock()
	if c.pathCache == nil {
		c.pathCache = make(map[string]cachedPath)
	}
	if len(c.pathCache) >= maxCacheBucket {
		clear(c.pathCache)
	}
	c.pathCache[cid] = cachedPath{parts: append([]string(nil), parts...), at: time.Now()}
	c.cacheMu.Unlock()
	return parts, nil
}

func (c *Client) EnsureFolder(ctx context.Context, parentCID, name string) (string, error) {
	c.folderMu.Lock()
	defer c.folderMu.Unlock()

	offset := 0
	for range 100 {
		page, err := c.Files(ctx, parentCID, offset)
		if err != nil {
			return "", err
		}
		var matches []CloudFile
		for _, f := range page.Files {
			if f.IsDir && f.Name == name {
				matches = append(matches, f)
			}
		}
		if len(matches) > 1 {
			return "", &AdapterError{Code: "AMBIGUOUS_FOLDER", Step: name}
		}
		if len(matches) == 1 {
			return matches[0].FID, nil
		}
		if page.NextOffset == nil {
			break
		}
		offset = *page.NextOffset
	}

	form := url.Values{"pid": {parentCID}, "cname": {name}}
	resp, err := c.doJSON(ctx, http.MethodPost, c.webAPIBase+"/files/add", form, true)
	if err != nil {
		return "", err
	}
	cid := firstString(resp, "cid", "file_id")
	if cid == "" {
		if data, ok := resp["data"].(map[string]any); ok {
			cid = firstString(data, "cid", "file_id")
		}
	}
	if cid == "" {
		return "", &AdapterError{Code: "FOLDER_CREATE_UNKNOWN", Uncertain: true}
	}
	c.InvalidateDirCache(parentCID)
	return cid, nil
}

func (c *Client) BatchMove(ctx context.Context, sourceCID string, fids []string, targetCID string) error {
	if len(fids) == 0 {
		return nil
	}
	anySucceeded := false
	defer func() {
		if anySucceeded {
			c.InvalidateDirCache(sourceCID, targetCID)
		}
	}()
	const chunkSize = 50
	for i := 0; i < len(fids); i += chunkSize {
		end := i + chunkSize
		if end > len(fids) {
			end = len(fids)
		}
		form := url.Values{"pid": {targetCID}}
		for j, fid := range fids[i:end] {
			form.Set(fmt.Sprintf("fid[%d]", j), fid)
		}
		var lastErr error
		for attempt := 0; attempt < 4; attempt++ {
			_, lastErr = c.doJSON(ctx, http.MethodPost, c.webAPIBase+"/files/move", form, true)
			if lastErr == nil {
				break
			}
			var aErr *AdapterError
			if !errors.As(lastErr, &aErr) || aErr.RemoteCode != "990009" {
				return lastErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(4 * time.Second):
			}
		}
		if lastErr != nil {
			return lastErr
		}
		anySucceeded = true
	}
	return nil
}

// BatchDelete moves up to 50 FIDs per HTTP request into the 115 recycle bin (/rb/delete).
func (c *Client) BatchDelete(ctx context.Context, sourceCID string, fids []string) error {
	if len(fids) == 0 {
		return nil
	}
	anySucceeded := false
	defer func() {
		if !anySucceeded {
			return
		}
		if sourceCID == "" {
			c.InvalidateDirCache()
		} else {
			c.InvalidateDirCache(sourceCID)
		}
	}()
	const chunkSize = 50
	for i := 0; i < len(fids); i += chunkSize {
		end := i + chunkSize
		if end > len(fids) {
			end = len(fids)
		}
		form := url.Values{"ignore_warn": {"1"}}
		for j, fid := range fids[i:end] {
			form.Set(fmt.Sprintf("fid[%d]", j), fid)
		}
		var lastErr error
		for attempt := 0; attempt < 4; attempt++ {
			_, lastErr = c.doJSON(ctx, http.MethodPost, c.webAPIBase+"/rb/delete", form, true)
			if lastErr == nil {
				break
			}
			var aErr *AdapterError
			if !errors.As(lastErr, &aErr) || aErr.RemoteCode != "990009" {
				return lastErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(4 * time.Second):
			}
		}
		if lastErr != nil {
			return lastErr
		}
		anySucceeded = true
	}
	return nil
}

// BatchRename renames up to 50 files/folders per HTTP request via /files/batch_rename.
func (c *Client) BatchRename(ctx context.Context, sourceCID string, renames map[string]string) error {
	if len(renames) == 0 {
		return nil
	}
	fids := make([]string, 0, len(renames))
	for fid := range renames {
		fids = append(fids, fid)
	}
	anySucceeded := false
	defer func() {
		if !anySucceeded {
			return
		}
		if sourceCID == "" {
			c.InvalidateDirCache()
		} else {
			c.InvalidateDirCache(sourceCID)
		}
	}()
	const chunkSize = 50
	for i := 0; i < len(fids); i += chunkSize {
		end := i + chunkSize
		if end > len(fids) {
			end = len(fids)
		}
		form := url.Values{}
		for _, fid := range fids[i:end] {
			form.Set(fmt.Sprintf("files_new_name[%s]", fid), renames[fid])
		}
		var lastErr error
		for attempt := 0; attempt < 4; attempt++ {
			_, lastErr = c.doJSON(ctx, http.MethodPost, c.webAPIBase+"/files/batch_rename", form, true)
			if lastErr == nil {
				break
			}
			var aErr *AdapterError
			if !errors.As(lastErr, &aErr) || aErr.RemoteCode != "990009" {
				return lastErr
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(4 * time.Second):
			}
		}
		if lastErr != nil {
			return lastErr
		}
		anySucceeded = true
	}
	return nil
}

// ExportDirResult represents the status of a 115 server-side directory tree export task.
type ExportDirResult struct {
	Done     bool   `json:"done"`
	ExportID string `json:"export_id"`
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	PickCode string `json:"pick_code"`
}

// ExportDirStart starts a 115 Web server-side directory tree export task (POST /files/export_dir).
// When layerLimit <= 0, 115 exports all hierarchy levels server-side without client-side BFS spam.
func (c *Client) ExportDirStart(ctx context.Context, cid string, layerLimit int) (string, error) {
	if strings.TrimSpace(cid) == "" {
		cid = "0"
	}
	form := url.Values{
		"file_ids": {strings.TrimSpace(cid)},
		"target":   {"U_1_0"},
	}
	if layerLimit > 0 {
		if layerLimit > 25 {
			layerLimit = 25
		}
		form.Set("layer_limit", strconv.Itoa(layerLimit))
	}
	resp, err := c.doJSON(ctx, http.MethodPost, c.webAPIBase+"/files/export_dir", form, true)
	if err != nil {
		return "", err
	}
	exportID := ""
	if data, ok := resp["data"].(map[string]any); ok {
		exportID = firstString(data, "export_id")
	}
	if exportID == "" {
		exportID = firstString(resp, "export_id")
	}
	if exportID == "" {
		return "", &AdapterError{Code: "EXPORT_DIR_START_FAILED"}
	}
	return exportID, nil
}

// ExportDirStatus polls a 115 server-side directory tree export task (GET /files/export_dir?export_id=...).
func (c *Client) ExportDirStatus(ctx context.Context, exportID string) (ExportDirResult, error) {
	q := url.Values{"export_id": {strings.TrimSpace(exportID)}}
	resp, err := c.doJSON(ctx, http.MethodGet, c.webAPIBase+"/files/export_dir?"+q.Encode(), nil, false)
	if err != nil {
		return ExportDirResult{}, err
	}
	res := ExportDirResult{ExportID: strings.TrimSpace(exportID)}
	data, ok := resp["data"].(map[string]any)
	if !ok || len(data) == 0 {
		return res, nil
	}
	if id := firstString(data, "export_id"); id != "" {
		res.ExportID = id
	}
	res.FileID = firstString(data, "file_id")
	res.FileName = firstString(data, "file_name")
	res.PickCode = firstString(data, "pick_code")
	if res.PickCode != "" || res.FileID != "" {
		res.Done = true
	}
	return res, nil
}

// DownloadFileBytes downloads a 115 file into memory up to maxBytes using the resolved DownloadInfo headers.
func (c *Client) DownloadFileBytes(ctx context.Context, info DownloadInfo, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(info.URL) == "" {
		return nil, &AdapterError{Code: "DOWNLOAD_URL_EMPTY"}
	}
	if maxBytes <= 0 {
		maxBytes = 32 * 1024 * 1024
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range info.Headers {
		if strings.TrimSpace(k) != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get("User-Agent") == "" && c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	if req.Header.Get("Cookie") == "" && c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusForbidden {
		c.gov.Failure("AUTH_OR_CHALLENGE_REQUIRED", time.Now())
		if c.onCooldown != nil {
			c.onCooldown(45 * time.Minute)
		}
		return nil, &AdapterError{Code: "AUTH_OR_CHALLENGE_REQUIRED", RemoteCode: strconv.Itoa(resp.StatusCode)}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		c.gov.Failure("REMOTE_RATE_LIMIT", time.Now())
		if c.onCooldown != nil {
			c.onCooldown(10 * time.Minute)
		}
		return nil, &AdapterError{Code: "REMOTE_RATE_LIMIT", RemoteCode: "429"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &AdapterError{Code: "DOWNLOAD_HTTP_ERROR", RemoteCode: strconv.Itoa(resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, &AdapterError{Code: "EXPORT_FILE_TOO_LARGE"}
	}
	return raw, nil
}

func (c *Client) DownloadURL(ctx context.Context, pickcode string) (DownloadInfo, error) {
	key, err := GenerateM115Key()
	if err != nil {
		return DownloadInfo{}, &AdapterError{Code: "DOWNLOAD_CAPABILITY_UNAVAILABLE"}
	}
	payload, _ := json.Marshal(map[string]string{"pickcode": pickcode})
	encoded := M115Encode(payload, key)
	rawURL := fmt.Sprintf("%s/app/chrome/downurl?t=%d", c.proAPIBase, time.Now().Unix())
	resp, respCookies, err := c.doJSONWithCookies(ctx, http.MethodPost, rawURL, url.Values{"data": {encoded}}, false)
	if err != nil {
		return DownloadInfo{}, err
	}
	encData := firstString(resp, "data")
	if encData == "" {
		return DownloadInfo{}, &AdapterError{Code: "DOWNLOAD_CAPABILITY_UNAVAILABLE"}
	}
	plain, err := M115Decode(encData, key)
	if err != nil {
		return DownloadInfo{}, &AdapterError{Code: "DOWNLOAD_CAPABILITY_UNAVAILABLE"}
	}
	var decoded map[string]any
	if err := json.Unmarshal(plain, &decoded); err != nil {
		return DownloadInfo{}, &AdapterError{Code: "DOWNLOAD_CAPABILITY_UNAVAILABLE"}
	}
	mergedCookie := c.cookie
	if len(respCookies) > 0 {
		parts := []string{strings.TrimRight(strings.TrimSpace(c.cookie), ";")}
		for _, ck := range respCookies {
			if ck != nil && ck.Name != "" {
				parts = append(parts, ck.Name+"="+ck.Value)
			}
		}
		mergedCookie = strings.Join(parts, "; ")
	}
	for _, val := range decoded {
		if m, ok := val.(map[string]any); ok {
			if urlObj, ok := m["url"].(map[string]any); ok {
				if u := firstString(urlObj, "url"); u != "" {
					return DownloadInfo{
						URL: u,
						Headers: map[string]string{
							"User-Agent": c.userAgent,
							"Cookie":     mergedCookie,
						},
						SHA1: strings.ToLower(firstString(m, "sha1")),
					}, nil
				}
			}
		}
	}
	return DownloadInfo{}, &AdapterError{Code: "DOWNLOAD_CAPABILITY_UNAVAILABLE"}
}

func verifyBreadcrumb(raw any, cid string) bool {
	parts := extractBreadcrumb(raw)
	return len(parts) > 0 && parts[len(parts)-1] == cid
}

type PathSegment struct {
	CID  string `json:"cid"`
	Name string `json:"name"`
}

func extractBreadcrumbSegments(raw any) []PathSegment {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]PathSegment, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			id := firstString(m, "cid", "file_id")
			if id == "" {
				continue
			}
			name := firstString(m, "name")
			if name == "" {
				if id == "0" {
					name = "115 根目录"
				} else {
					name = id
				}
			}
			out = append(out, PathSegment{CID: id, Name: name})
		}
	}
	return out
}

func (c *Client) DirectoryBreadcrumbs(ctx context.Context, cid string) ([]PathSegment, error) {
	if err := c.gov.CircuitErr(time.Now()); err != nil {
		return nil, err
	}
	resp, err := c.fetchFilesJSON(ctx, cid, 0, 1)
	if err != nil {
		return nil, err
	}
	if _, err := verifyCIDResponse(resp, cid); err != nil {
		return nil, err
	}
	segs := extractBreadcrumbSegments(resp["path"])
	if len(segs) == 0 {
		if cid == "0" {
			return []PathSegment{{CID: "0", Name: "115 根目录"}}, nil
		}
		return []PathSegment{{CID: "0", Name: "115 根目录"}, {CID: cid, Name: cid}}, nil
	}
	return segs, nil
}

func extractBreadcrumb(raw any) []string {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			if id := firstString(m, "cid", "file_id"); id != "" {
				out = append(out, id)
			}
		}
	}
	return out
}

func extractUIDFromCookie(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && strings.EqualFold(kv[0], "UID") {
			if idx := strings.IndexByte(kv[1], '_'); idx > 0 {
				return kv[1][:idx]
			}
			return kv[1]
		}
	}
	return ""
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if t != "" {
				return t
			}
		case float64:
			return strconv.FormatInt(int64(t), 10)
		case json.Number:
			return t.String()
		}
	}
	return ""
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		if f, err := t.Float64(); err == nil {
			return int64(f)
		}
		return 0
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return 0
	}
}
