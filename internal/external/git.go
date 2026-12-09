package external

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GitConfig stores optional GitHub collaboration settings (S-EXT-05).
// TokenSealed is stored encrypted via Store.Seal; ProxyURL is scoped strictly to Git calls.
type GitConfig struct {
	Enabled            bool   `json:"enabled"`
	Repo               string `json:"repo"`   // owner/repo
	Branch             string `json:"branch"` // default main
	TreesDir           string `json:"trees_dir"`
	PlansDir           string `json:"plans_dir"`
	ProxyURL           string `json:"proxy_url,omitempty"`
	AutoCleanAfterExec bool   `json:"auto_clean_after_exec"`
	TokenSealed        string `json:"token_sealed,omitempty"`
}

// GitClient interacts with GitHub Contents API with an isolated optional HTTP proxy.
type GitClient struct {
	Cfg        GitConfig
	Token      string
	HTTPClient *http.Client
	APIBase    string
}

// NewGitClient creates an isolated GitHub client; ProxyURL only affects this client and NEVER 115 (S-EXT-05).
func NewGitClient(cfg GitConfig, plaintextToken string) (*GitClient, error) {
	if strings.TrimSpace(cfg.Repo) == "" || !strings.Contains(cfg.Repo, "/") {
		return nil, errors.New("GIT_REPO_REQUIRED (owner/repo)")
	}
	if cfg.Branch == "" {
		cfg.Branch = "main"
	}
	if cfg.TreesDir == "" {
		cfg.TreesDir = "trees"
	}
	if cfg.PlansDir == "" {
		cfg.PlansDir = "plans"
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(cfg.ProxyURL) != "" {
		u, err := url.Parse(strings.TrimSpace(cfg.ProxyURL))
		if err != nil {
			return nil, fmt.Errorf("INVALID_GIT_PROXY: %w", err)
		}
		tr.Proxy = http.ProxyURL(u)
	} else {
		tr.Proxy = nil
	}
	return &GitClient{
		Cfg:        cfg,
		Token:      strings.TrimSpace(plaintextToken),
		HTTPClient: &http.Client{Timeout: 25 * time.Second, Transport: tr},
		APIBase:    "https://api.github.com",
	}, nil
}

// PutFile creates or updates a file in the configured repository (e.g. trees/<name>.json).
func (g *GitClient) PutFile(ctx context.Context, repoPath, message string, content []byte) error {
	if g.Token == "" {
		return errors.New("GIT_TOKEN_REQUIRED")
	}
	sha, _ := g.getFileSHA(ctx, repoPath)
	bodyObj := map[string]any{
		"message": message,
		"content": base64.StdEncoding.EncodeToString(content),
		"branch":  g.Cfg.Branch,
	}
	if sha != "" {
		bodyObj["sha"] = sha
	}
	raw, _ := json.Marshal(bodyObj)
	u := fmt.Sprintf("%s/repos/%s/contents/%s", g.APIBase, g.Cfg.Repo, strings.TrimPrefix(repoPath, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	g.setHeaders(req)
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("GITHUB_PUT_FAILED (%d): %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// ListDirFiles returns file paths inside a repo directory (e.g. plans/).
func (g *GitClient) ListDirFiles(ctx context.Context, dir string) ([]string, error) {
	u := fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s", g.APIBase, g.Cfg.Repo, strings.TrimPrefix(dir, "/"), url.QueryEscape(g.Cfg.Branch))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	g.setHeaders(req)
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GITHUB_LIST_FAILED (%d)", resp.StatusCode)
	}
	var items []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&items); err != nil {
		return nil, err
	}
	var out []string
	for _, it := range items {
		if it.Type == "file" {
			out = append(out, it.Path)
		}
	}
	return out, nil
}

// GetFile downloads and base64-decodes a single file from the repo.
func (g *GitClient) GetFile(ctx context.Context, repoPath string) ([]byte, string, error) {
	u := fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s", g.APIBase, g.Cfg.Repo, strings.TrimPrefix(repoPath, "/"), url.QueryEscape(g.Cfg.Branch))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	g.setHeaders(req)
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("GITHUB_GET_FAILED (%d)", resp.StatusCode)
	}
	var payload struct {
		SHA     string `json:"sha"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16*1024*1024)).Decode(&payload); err != nil {
		return nil, "", err
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(payload.Content, "\n", ""))
	return decoded, payload.SHA, err
}

// DeleteFile removes a file from the repo (used when auto_clean_after_exec is enabled).
func (g *GitClient) DeleteFile(ctx context.Context, repoPath, sha, message string) error {
	if g.Token == "" {
		return errors.New("GIT_TOKEN_REQUIRED")
	}
	if sha == "" {
		var err error
		sha, err = g.getFileSHA(ctx, repoPath)
		if err != nil {
			return err
		}
	}
	raw, _ := json.Marshal(map[string]any{"message": message, "sha": sha, "branch": g.Cfg.Branch})
	u := fmt.Sprintf("%s/repos/%s/contents/%s", g.APIBase, g.Cfg.Repo, strings.TrimPrefix(repoPath, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	g.setHeaders(req)
	resp, err := g.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("GITHUB_DELETE_FAILED (%d)", resp.StatusCode)
	}
	return nil
}

func (g *GitClient) getFileSHA(ctx context.Context, repoPath string) (string, error) {
	_, sha, err := g.GetFile(ctx, repoPath)
	return sha, err
}

func (g *GitClient) setHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "loom-sorter/1.0")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
}
