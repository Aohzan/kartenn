package config

import (
	"log/slog"
	"strings"
	"testing"
)

// urlWithPassword is a base URL with fake credentials, which Load rejects.
const urlWithPassword = "https://me:secret@example.org" //nolint:gosec // G101: fake test credentials

// badURLWithPassword is not a URL (a space in the host) and holds fake
// credentials.
const badURLWithPassword = "https://me:secret@auth example.org/logout" //nolint:gosec // G101: fake test credentials

// oidcVars are the required OIDC settings, added to every env of the tests.
var oidcVars = map[string]string{
	"KARTENN_OIDC_ISSUER":        "https://auth.example.org",
	"KARTENN_OIDC_CLIENT_ID":     "kartenn",
	"KARTENN_OIDC_CLIENT_SECRET": "s3cr3t-value",
}

// env returns a getenv with vars on top of oidcVars; an empty value unsets
// a variable.
func env(vars map[string]string) func(string) string {
	return func(key string) string {
		if v, ok := vars[key]; ok {
			return v
		}
		return oidcVars[key]
	}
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
	if cfg.TimeZone.String() != "Europe/Paris" {
		t.Errorf("TimeZone = %v, want Europe/Paris", cfg.TimeZone)
	}
	want := OIDC{Issuer: "https://auth.example.org", ClientID: "kartenn", ClientSecret: "s3cr3t-value"}
	if cfg.OIDC != want {
		t.Errorf("OIDC = %+v, want %+v", cfg.OIDC, want)
	}
}

func TestLoadAcceptsLocalHTTPIssuers(t *testing.T) {
	for _, issuer := range []string{
		"http://localhost:5556/dex",
		"http://127.0.0.1:5556",
		"http://[::1]:5556/dex",
		"https://auth.example.org/realms/home/",
	} {
		cfg, err := Load(env(map[string]string{"KARTENN_OIDC_ISSUER": issuer}))
		if err != nil {
			t.Errorf("%s: %v", issuer, err)
			continue
		}
		if cfg.OIDC.Issuer != issuer {
			t.Errorf("Issuer = %q, want %q unchanged", cfg.OIDC.Issuer, issuer)
		}
	}
}

func TestLoadLogoutURL(t *testing.T) {
	for _, logout := range []string{
		"https://auth.example.org/logout?rd=https%3A%2F%2Fkartenn.example.org%2Flogin",
		"https://auth.example.org/logout",
		"http://localhost:9091/logout",
		"http://127.0.0.1:9091/logout",
	} {
		cfg, err := Load(env(map[string]string{"KARTENN_OIDC_LOGOUT_URL": logout}))
		if err != nil {
			t.Errorf("%s: %v", logout, err)
			continue
		}
		if cfg.OIDC.LogoutURL != logout {
			t.Errorf("LogoutURL = %q, want %q unchanged", cfg.OIDC.LogoutURL, logout)
		}
	}
}

func TestLoadInvalidLogoutURLHidesItsValue(t *testing.T) {
	_, err := Load(env(map[string]string{"KARTENN_OIDC_LOGOUT_URL": badURLWithPassword}))
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "KARTENN_OIDC_LOGOUT_URL: not a valid URL: ") {
		t.Errorf("error %q does not give the parse error", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error %q prints the credentials", err)
	}
}

func TestLoadValues(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"KARTENN_ADDR":      "127.0.0.1:9000",
		"KARTENN_DATA_DIR":  "/data",
		"KARTENN_BASE_URL":  "https://cartes.example.org/",
		"KARTENN_LOG_LEVEL": "DEBUG",
		"KARTENN_TIMEZONE":  "America/Montreal",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9000" || cfg.DataDir != "/data" || cfg.LogLevel != slog.LevelDebug ||
		cfg.TimeZone.String() != "America/Montreal" {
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
		"address without port":      {"KARTENN_ADDR": "localhost"},
		"port out of range":         {"KARTENN_ADDR": ":70000"},
		"port zero":                 {"KARTENN_ADDR": ":0"},
		"named port":                {"KARTENN_ADDR": ":http"},
		"relative base URL":         {"KARTENN_BASE_URL": "/kartenn"},
		"other scheme":              {"KARTENN_BASE_URL": "ftp://example.org"},
		"base URL with a path":      {"KARTENN_BASE_URL": "https://example.org/kartenn"},
		"base URL with query":       {"KARTENN_BASE_URL": "https://example.org/?a=b"},
		"base URL with fragment":    {"KARTENN_BASE_URL": "https://example.org/#top"},
		"base URL with user":        {"KARTENN_BASE_URL": urlWithPassword},
		"unknown log level":         {"KARTENN_LOG_LEVEL": "verbose"},
		"unknown time zone":         {"KARTENN_TIMEZONE": "Europe/Atlantis"},
		"host time zone":            {"KARTENN_TIMEZONE": "Local"},
		"time zone path":            {"KARTENN_TIMEZONE": "../../etc/passwd"},
		"no issuer":                 {"KARTENN_OIDC_ISSUER": ""},
		"relative issuer":           {"KARTENN_OIDC_ISSUER": "auth.example.org"},
		"remote http issuer":        {"KARTENN_OIDC_ISSUER": "http://auth.example.org"},
		"issuer with query":         {"KARTENN_OIDC_ISSUER": "https://auth.example.org/?a=b"},
		"issuer with user":          {"KARTENN_OIDC_ISSUER": urlWithPassword},
		"other issuer scheme":       {"KARTENN_OIDC_ISSUER": "ftp://auth.example.org"},
		"no client id":              {"KARTENN_OIDC_CLIENT_ID": ""},
		"no client secret":          {"KARTENN_OIDC_CLIENT_SECRET": ""},
		"relative logout URL":       {"KARTENN_OIDC_LOGOUT_URL": "/logout"},
		"logout URL without scheme": {"KARTENN_OIDC_LOGOUT_URL": "auth.example.org/logout"},
		"remote http logout URL":    {"KARTENN_OIDC_LOGOUT_URL": "http://auth.example.org/logout"},
		"other logout URL scheme":   {"KARTENN_OIDC_LOGOUT_URL": "javascript://auth.example.org/%0aalert(1)"},
		"logout URL with user":      {"KARTENN_OIDC_LOGOUT_URL": urlWithPassword + "/logout"},
		"logout URL with fragment":  {"KARTENN_OIDC_LOGOUT_URL": "https://auth.example.org/logout#top"},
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
		"KARTENN_ADDR":            "nope",
		"KARTENN_BASE_URL":        urlWithPassword,
		"KARTENN_LOG_LEVEL":       "loud",
		"KARTENN_TIMEZONE":        "Mars/Olympus",
		"KARTENN_OIDC_ISSUER":     urlWithPassword,
		"KARTENN_OIDC_CLIENT_ID":  "",
		"KARTENN_OIDC_LOGOUT_URL": "http://auth.example.org/logout",
	}))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, name := range []string{"KARTENN_ADDR", "KARTENN_BASE_URL", "KARTENN_LOG_LEVEL", "KARTENN_TIMEZONE", "KARTENN_OIDC_ISSUER", "KARTENN_OIDC_CLIENT_ID", "KARTENN_OIDC_LOGOUT_URL"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), oidcVars["KARTENN_OIDC_CLIENT_SECRET"]) {
		t.Error("the error must not print credentials")
	}
}

func TestLoadEncryptionKeys(t *testing.T) {
	const (
		key1 = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=" //nolint:gosec // G101: test key
		key2 = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8=" //nolint:gosec // G101: test key
	)
	cfg, err := Load(env(nil))
	if err != nil || cfg.EncryptionKey != nil || cfg.OldEncryptionKeys != nil {
		t.Fatalf("without a key: %v, %x, %x", err, cfg.EncryptionKey, cfg.OldEncryptionKeys)
	}
	cfg, err = Load(env(map[string]string{"KARTENN_ENCRYPTION_KEY": key1, "KARTENN_ENCRYPTION_OLD_KEYS": " " + key2 + " "}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.EncryptionKey) != 32 || cfg.EncryptionKey[31] != 31 || len(cfg.OldEncryptionKeys) != 1 || cfg.OldEncryptionKeys[0][0] != 32 {
		t.Errorf("keys = %x, %x", cfg.EncryptionKey, cfg.OldEncryptionKeys)
	}

	for name, vars := range map[string]map[string]string{
		"short key":         {"KARTENN_ENCRYPTION_KEY": "AAECAwQFBgcICQoLDA0ODw=="},
		"url base64":        {"KARTENN_ENCRYPTION_KEY": "-_-_" + key1[4:]},
		"old without key":   {"KARTENN_ENCRYPTION_OLD_KEYS": key2},
		"old is the key":    {"KARTENN_ENCRYPTION_KEY": key1, "KARTENN_ENCRYPTION_OLD_KEYS": key1},
		"old twice":         {"KARTENN_ENCRYPTION_KEY": key1, "KARTENN_ENCRYPTION_OLD_KEYS": key2 + "," + key2},
		"invalid old key":   {"KARTENN_ENCRYPTION_KEY": key1, "KARTENN_ENCRYPTION_OLD_KEYS": key2 + ",x"},
		"empty old in list": {"KARTENN_ENCRYPTION_KEY": key1, "KARTENN_ENCRYPTION_OLD_KEYS": key2 + ","},
	} {
		_, err := Load(env(vars))
		if err == nil || !strings.Contains(err.Error(), "KARTENN_ENCRYPTION_") {
			t.Errorf("%s: %v, want an error", name, err)
			continue
		}
		for _, v := range vars {
			if strings.Contains(err.Error(), v) {
				t.Errorf("%s: the error repeats a key: %v", name, err)
			}
		}
	}
}
