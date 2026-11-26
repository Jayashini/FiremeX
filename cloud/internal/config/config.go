// Package config loads and validates configuration for the FiremeX Cloud
// licensing service from environment variables (and an optional local .env file).
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for the cloud licensing HTTP server.
type Config struct {
	Env                   string
	Port                  string
	StorageMode           string
	DatabaseDSN           string
	SigningKID            string
	SigningPrivateKeyPath string
	AdminToken            string
	RefreshInterval       time.Duration
	ActivateRatePerMin    int
	RefreshRatePerMin     int
	TrustProxyHeaders     bool
	CORSOrigins           []string
}

// LoadDotEnv reads KEY=VALUE pairs from path into the process environment if
// the file exists, without overwriting variables already set in the shell.
func LoadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
	return scanner.Err()
}

// Load parses and validates environment configuration.
func Load() (Config, error) {
	envName := strings.ToLower(envOr("CLOUD_ENV", "development"))
	dsn := strings.TrimSpace(os.Getenv("CLOUD_DATABASE_DSN"))

	defaultStorage := "memory"
	if dsn != "" || envName == "production" {
		defaultStorage = "postgres"
	}
	storageMode := strings.ToLower(envOr("CLOUD_STORAGE_MODE", defaultStorage))

	refreshSecs, err := envInt("CLOUD_REFRESH_INTERVAL_SECONDS", 21600, 60, 7*24*3600)
	if err != nil {
		return Config{}, err
	}
	activateRate, err := envInt("CLOUD_RATE_LIMIT_ACTIVATE_PER_MIN", 10, 1, 1000)
	if err != nil {
		return Config{}, err
	}
	refreshRate, err := envInt("CLOUD_RATE_LIMIT_REFRESH_PER_MIN", 60, 1, 5000)
	if err != nil {
		return Config{}, err
	}
	trustProxy, err := envBool("CLOUD_TRUST_PROXY_HEADERS", false)
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		Env:                   envName,
		Port:                  envOr("CLOUD_PORT", "8090"),
		StorageMode:           storageMode,
		DatabaseDSN:           dsn,
		SigningKID:            envOr("CLOUD_SIGNING_KID", "fmx-sign-2026-q4"),
		SigningPrivateKeyPath: envOr("CLOUD_SIGNING_PRIVATE_KEY_PATH", "secrets/signing.ed25519.key"),
		AdminToken:            strings.TrimSpace(os.Getenv("CLOUD_ADMIN_TOKEN")),
		RefreshInterval:       time.Duration(refreshSecs) * time.Second,
		ActivateRatePerMin:    activateRate,
		RefreshRatePerMin:     refreshRate,
		TrustProxyHeaders:     trustProxy,
		CORSOrigins:           splitCSV(envOr("CLOUD_CORS_ORIGINS", "http://localhost:5173,http://localhost:5174")),
	}

	if cfg.StorageMode != "memory" && cfg.StorageMode != "postgres" {
		return Config{}, fmt.Errorf("invalid CLOUD_STORAGE_MODE %q (expected memory or postgres)", cfg.StorageMode)
	}
	if cfg.StorageMode == "postgres" && cfg.DatabaseDSN == "" {
		return Config{}, errors.New("CLOUD_DATABASE_DSN is required when CLOUD_STORAGE_MODE=postgres")
	}
	if cfg.SigningKID == "" {
		return Config{}, errors.New("CLOUD_SIGNING_KID is required")
	}
	if cfg.Env == "production" {
		if cfg.StorageMode != "postgres" {
			return Config{}, errors.New("production requires CLOUD_STORAGE_MODE=postgres")
		}
		if cfg.AdminToken == "" || strings.HasPrefix(cfg.AdminToken, "replace-with-") || len(cfg.AdminToken) < 24 {
			return Config{}, errors.New("production requires a strong CLOUD_ADMIN_TOKEN (>= 24 chars)")
		}
		if cfg.SigningPrivateKeyPath == "" {
			return Config{}, errors.New("production requires CLOUD_SIGNING_PRIVATE_KEY_PATH")
		}
	}

	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback, minVal, maxVal int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, fmt.Errorf("invalid %s=%q (expected %d..%d)", key, raw, minVal, maxVal)
	}
	return v, nil
}

func envBool(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s=%q (expected bool)", key, raw)
	}
	return v, nil
}

func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
