package handoff

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// InheritResult describes what was auto-inherited or synced from Loom's shared data directory.
type InheritResult struct {
	Inherited    bool
	CookieSynced bool
	LoomDBPath   string
	RootCID      string
	SourcesAdded int
}

type loomP115Config struct {
	Cookie       string `json:"cookie,omitempty"`
	CookieSealed string `json:"cookie_sealed,omitempty"`
	CloudRootCID string `json:"cloud_root_cid"`
}

type loomLocalPathsConfig struct {
	MediaRoot string `json:"media_root"`
}

// InheritFromLoom performs a read-only sync from an adjacent Loom database on startup:
//   - Always syncs Loom's 115 Cookie whenever it changes in loom.db (tracked by sha256 hash).
//   - On first run, also inherits cloud_root_cid, local media root, and seeds default plan_only sources.
func InheritFromLoom(loomDataDir, mediaRoot string, store *storage.Store, updateSettings func(cookie string, forceCookie bool, cloudRootCID, loomMediaRoot string) error) (InheritResult, error) {
	var res InheritResult
	loomDataDir = strings.TrimSpace(loomDataDir)
	if loomDataDir == "" || store == nil {
		return res, nil
	}

	dbPath := filepath.Join(loomDataDir, "loom.db")
	if _, err := os.Stat(dbPath); err != nil {
		return res, nil
	}
	res.LoomDBPath = dbPath

	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(3000)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return res, fmt.Errorf("open loom.db read-only: %w", err)
	}
	defer db.Close()

	var cookie string
	var cloudRootCID string
	if raw, ok := readLoomKV(db, "p115_config"); ok {
		var pc loomP115Config
		if err := json.Unmarshal([]byte(raw), &pc); err == nil {
			cloudRootCID = strings.TrimSpace(pc.CloudRootCID)
			if pc.CookieSealed != "" {
				if dec, err := decryptLoomSecret(loomDataDir, pc.CookieSealed); err == nil && dec != "" {
					cookie = dec
				}
			} else if strings.TrimSpace(pc.Cookie) != "" {
				cookie = strings.TrimSpace(pc.Cookie)
			}
		}
	}

	var loomMediaRoot string
	if raw, ok := readLoomKV(db, "local_paths_config"); ok {
		var lp loomLocalPathsConfig
		if err := json.Unmarshal([]byte(raw), &lp); err == nil && strings.TrimSpace(lp.MediaRoot) != "" {
			loomMediaRoot = filepath.Clean(strings.TrimSpace(lp.MediaRoot))
		}
	}

	var doneMarker string
	firstRun := true
	if ok, _ := store.GetJSON("loom_inherited_from", &doneMarker); ok && doneMarker != "" {
		firstRun = false
	}

	var lastCookieHash string
	_, _ = store.GetJSON("loom_last_cookie_hash", &lastCookieHash)
	curCookieHash := ""
	if cookie != "" {
		sum := sha256.Sum256([]byte(cookie))
		curCookieHash = hex.EncodeToString(sum[:])
	}
	cookieChanged := curCookieHash != "" && curCookieHash != lastCookieHash

	if cookieChanged || firstRun {
		if updateSettings != nil {
			rootToApply := ""
			mediaToApply := ""
			if firstRun {
				rootToApply = cloudRootCID
				mediaToApply = loomMediaRoot
			}
			cookieToApply := ""
			if cookieChanged {
				cookieToApply = cookie
			}
			if cookieToApply != "" || (rootToApply != "" && rootToApply != "0") || mediaToApply != "" {
				if err := updateSettings(cookieToApply, cookieChanged, rootToApply, mediaToApply); err != nil {
					return res, err
				}
			}
		}
		if cookieChanged {
			_ = store.SetJSON("loom_last_cookie_hash", curCookieHash)
			res.CookieSynced = true
		}
		res.RootCID = cloudRootCID
	}

	if firstRun {
		// Seed default plan_only sources if sorter currently has none.
		if existing, err := store.ListSources(); err == nil && len(existing) == 0 {
			localRoot := mediaRoot
			if loomMediaRoot != "" {
				if st, err := os.Stat(loomMediaRoot); err == nil && st.IsDir() {
					localRoot = loomMediaRoot
				}
			}
			if localRoot != "" {
				if _, err := store.SaveSource(storage.Source{
					Name:    "Loom 本地媒体目录",
					Kind:    "manual",
					Backend: "local",
					RootRef: localRoot,
					Policy:  "plan_only",
					Enabled: true,
				}); err == nil {
					res.SourcesAdded++
				}
			}
			if cookie != "" {
				cid := cloudRootCID
				if cid == "" {
					cid = "0"
				}
				if _, err := store.SaveSource(storage.Source{
					Name:    "Loom 115 网盘目录",
					Kind:    "manual",
					Backend: "p115",
					RootRef: cid,
					Policy:  "plan_only",
					Enabled: true,
				}); err == nil {
					res.SourcesAdded++
				}
			}
		}
		_ = store.SetJSON("loom_inherited_from", dbPath)
		res.Inherited = true
	}

	return res, nil
}

// DetectLoomURL probes common Compose / localhost endpoints when SORTER_LOOM_URL is unset.
func DetectLoomURL() string {
	cli := &http.Client{Timeout: 800 * time.Millisecond}
	for _, base := range []string{"http://loom:5656", "http://127.0.0.1:5656"} {
		ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
		if err != nil {
			cancel()
			continue
		}
		resp, err := cli.Do(req)
		cancel()
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 500 {
				return base
			}
		}
	}
	return ""
}

func readLoomKV(db *sql.DB, key string) (string, bool) {
	var val string
	err := db.QueryRow(`SELECT value_json FROM kv_settings WHERE key = ?`, key).Scan(&val)
	if err != nil || strings.TrimSpace(val) == "" {
		return "", false
	}
	return val, true
}

func decryptLoomSecret(loomDataDir, encoded string) (string, error) {
	rawKey, err := loadLoomHexKey(loomDataDir)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(rawKey)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	ns := aead.NonceSize()
	if len(data) < ns {
		return "", fmt.Errorf("ciphertext too short")
	}
	plain, err := aead.Open(nil, data[:ns], data[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func loadLoomHexKey(loomDataDir string) ([]byte, error) {
	if envHex := strings.TrimSpace(os.Getenv("LOOM_SECRET_KEY")); envHex != "" {
		decoded, err := hex.DecodeString(envHex)
		if err == nil && len(decoded) == 32 {
			return decoded, nil
		}
	}
	data, err := os.ReadFile(filepath.Join(loomDataDir, "secret.key"))
	if err != nil {
		return nil, err
	}
	decoded, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(decoded) != 32 {
		return nil, fmt.Errorf("invalid loom secret.key")
	}
	return decoded, nil
}
