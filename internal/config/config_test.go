package config

import (
	"log/slog"
	"strings"
	"testing"
)

// urlWithPassword is a base URL with fake credentials, which Load rejects.
const urlWithPassword = "https://me:secret@example.org" //nolint:gosec // G101: fake test credentials

func env(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != ":8080" {
		t.Errorf("Addr = %q, want :8080", cfg.Addr)
	}
	if cfg.DataDir != "data" {
		t.Errorf("DataDir = %q, want data", cfg.DataDir)
	}
	if got := cfg.BaseURL.String(); got != "http://localhost:8080" {
		t.Errorf("BaseURL = %q, want http://localhost:8080", got)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want INFO", cfg.LogLevel)
	}
}

func TestLoadValues(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"KARTENN_ADDR":      "127.0.0.1:9000",
		"KARTENN_DATA_DIR":  "/data",
		"KARTENN_BASE_URL":  "https://cartes.example.org/",
		"KARTENN_LOG_LEVEL": "DEBUG",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9000" || cfg.DataDir != "/data" || cfg.LogLevel != slog.LevelDebug {
		t.Errorf("cfg = %+v", cfg)
	}
	if got := cfg.BaseURL.String(); got != "https://cartes.example.org" {
		t.Errorf("BaseURL = %q, want the URL without its trailing slash", got)
	}
}

func TestLoadDefaultBaseURLFollowsThePort(t *testing.T) {
	cfg, err := Load(env(map[string]string{"KARTENN_ADDR": ":9090"}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.BaseURL.String(); got != "http://localhost:9090" {
		t.Errorf("BaseURL = %q, want http://localhost:9090", got)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := map[string]map[string]string{
		"address without port":   {"KARTENN_ADDR": "localhost"},
		"port out of range":      {"KARTENN_ADDR": ":70000"},
		"port zero":              {"KARTENN_ADDR": ":0"},
		"named port":             {"KARTENN_ADDR": ":http"},
		"relative base URL":      {"KARTENN_BASE_URL": "/kartenn"},
		"other scheme":           {"KARTENN_BASE_URL": "ftp://example.org"},
		"base URL with a path":   {"KARTENN_BASE_URL": "https://example.org/kartenn"},
		"base URL with query":    {"KARTENN_BASE_URL": "https://example.org/?a=b"},
		"base URL with fragment": {"KARTENN_BASE_URL": "https://example.org/#top"},
		"base URL with user":     {"KARTENN_BASE_URL": urlWithPassword},
		"unknown log level":      {"KARTENN_LOG_LEVEL": "verbose"},
	}
	for name, vars := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(env(vars)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestLoadReportsEveryError(t *testing.T) {
	_, err := Load(env(map[string]string{
		"KARTENN_ADDR":      "nope",
		"KARTENN_BASE_URL":  urlWithPassword,
		"KARTENN_LOG_LEVEL": "loud",
	}))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, name := range []string{"KARTENN_ADDR", "KARTENN_BASE_URL", "KARTENN_LOG_LEVEL"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("the error must not print credentials")
	}
}
