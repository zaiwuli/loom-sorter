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

// Load reads configuration from SORTER_* environment variables with safe defaults.
func Load() Config {
	dataDir := envOr("SORTER_DATA_DIR", "./data")
	workDir := envOr("SORTER_WORK_DIR", "/work")
	handoffDir := strings.TrimSpace(os.Getenv("SORTER_HANDOFF_DIR"))
	if handoffDir == "" {
		handoffDir = filepath.Join(workDir, ".loom-handoff")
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
		MediaRoot:          envOr("SORTER_MEDIA_ROOT", "/media"),
		WorkDir:            workDir,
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
