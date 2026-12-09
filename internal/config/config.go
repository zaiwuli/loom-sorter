package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config holds runtime configuration for loom-sorter.
type Config struct {
	ListenAddr         string
	DataDir            string
	LoomDataDir        string
	MediaRoot          string
	WorkDir            string
	HandoffDir         string
	LoomURL            string
	LoomToken          string
	OCRURL             string
	SecretKey          string
	P115HourlyLimit    int
	P115DailyLimit     int
	TrashRetentionDays int
	Version            string
}

// Load reads configuration from SORTER_* (with LOOM_* fallback) environment variables.
func Load() Config {
	rawDataDir := strings.TrimSpace(os.Getenv("SORTER_DATA_DIR"))
	baseDataDir := rawDataDir
	if baseDataDir == "" {
		baseDataDir = "/data"
	}
	baseDataDir = filepath.Clean(baseDataDir)

	dataDir := resolveSorterDataDir(baseDataDir)
	loomDataDir := resolveLoomDataDir(baseDataDir)

	workDir := firstEnv("SORTER_WORK_DIR", "LOOM_WORK_DIR", "ZHIJI_WORK_DIR")
	if workDir == "" {
		workDir = "/work"
	}
	handoffDir := strings.TrimSpace(os.Getenv("SORTER_HANDOFF_DIR"))
	if handoffDir == "" {
		handoffDir = resolveHandoffDir(workDir, loomDataDir, baseDataDir)
	}

	mediaRoot := firstEnv("SORTER_MEDIA_ROOT", "LOOM_MEDIA_ROOT", "ZHIJI_MEDIA_ROOT")
	if mediaRoot == "" {
		mediaRoot = "/media"
	}

	hourly := envInt("SORTER_P115_HOURLY_LIMIT", 200)
	if hourly <= 0 {
		hourly = 200
	}
	daily := envInt("SORTER_P115_DAILY_LIMIT", 1200)
	if daily <= 0 {
		daily = 1200
	}
	retention := envInt("SORTER_TRASH_RETENTION_DAYS", 30)
	if retention < 7 {
		retention = 7
	}
	if retention > 90 {
		retention = 90
	}

	return Config{
		ListenAddr:         envOr("SORTER_LISTEN", ":5657"),
		DataDir:            dataDir,
		LoomDataDir:        loomDataDir,
		MediaRoot:          filepath.Clean(mediaRoot),
		WorkDir:            filepath.Clean(workDir),
		HandoffDir:         handoffDir,
		LoomURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("SORTER_LOOM_URL")), "/"),
		LoomToken:          strings.TrimSpace(os.Getenv("SORTER_LOOM_TOKEN")),
		OCRURL:             strings.TrimRight(strings.TrimSpace(os.Getenv("SORTER_OCR_URL")), "/"),
		SecretKey:          strings.TrimSpace(os.Getenv("SORTER_SECRET_KEY")),
		P115HourlyLimit:    hourly,
		P115DailyLimit:     daily,
		TrashRetentionDays: retention,
		Version:            envOr("SORTER_VERSION", "1.0.0"),
	}
}

func resolveSorterDataDir(baseDataDir string) string {
	baseName := filepath.Base(baseDataDir)
	if baseName == "loom-sorter-data" || baseName == "loom-sorter" {
		_ = os.MkdirAll(baseDataDir, 0o755)
		return baseDataDir
	}
	// Backward compatibility: if sorter.db already exists directly in baseDataDir, keep using it.
	if fileExists(filepath.Join(baseDataDir, "sorter.db")) {
		return baseDataDir
	}
	// Auto-create clearly prefixed subdirs under shared /data: loom/ and loom-sorter-data/
	sorterSub := filepath.Join(baseDataDir, "loom-sorter-data")
	loomSub := filepath.Join(baseDataDir, "loom")
	if err := os.MkdirAll(sorterSub, 0o755); err == nil {
		_ = os.MkdirAll(loomSub, 0o755)
		return sorterSub
	}
	return baseDataDir
}

func resolveLoomDataDir(baseDataDir string) string {
	if explicit := strings.TrimSpace(os.Getenv("SORTER_LOOM_DATA_DIR")); explicit != "" {
		return filepath.Clean(explicit)
	}
	candidates := []string{
		filepath.Join(baseDataDir, "loom"),
		baseDataDir,
	}
	for _, dir := range candidates {
		if fileExists(filepath.Join(dir, "loom.db")) {
			return dir
		}
	}
	return filepath.Join(baseDataDir, "loom")
}

func resolveHandoffDir(workDir, loomDataDir, baseDataDir string) string {
	candidates := []string{
		filepath.Join(workDir, ".loom-handoff"),
		filepath.Join(loomDataDir, "handoff"),
		filepath.Join(baseDataDir, "handoff"),
		filepath.Join(baseDataDir, "loom", "handoff"),
	}
	for _, dir := range candidates {
		if dirExists(dir) {
			return dir
		}
	}
	return filepath.Join(loomDataDir, "handoff")
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
