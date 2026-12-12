package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/config"
	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
)

func noEnv(string) string { return "" }

// minimalEnv sets only the required variables; nothing calls the issuer.
func minimalEnv(key string) string {
	return map[string]string{
		"KARTENN_OIDC_ISSUER":        "https://auth.example.org",
		"KARTENN_OIDC_CLIENT_ID":     "kartenn",
		"KARTENN_OIDC_CLIENT_SECRET": "secret",
	}[key]
}

func TestHealthcheck(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	defer healthy.Close()
	if err := healthcheck(context.Background(), healthy.Listener.Addr().String()); err != nil {
		t.Fatalf("healthy server: %v", err)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer broken.Close()
	if err := healthcheck(context.Background(), broken.Listener.Addr().String()); err == nil {
		t.Fatal("broken server: want an error")
	}

	if err := healthcheck(context.Background(), "no-port"); err == nil {
		t.Fatal("invalid address: want an error")
	}
}

func TestRunVersionAndUnknownCommand(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version"}, &out, noEnv); err != nil {
		t.Fatalf("version: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != version {
		t.Fatalf("version printed %q, want %q", got, version)
	}

	if err := run([]string{"nope"}, &out, noEnv); err == nil {
		t.Fatal("unknown command: want an error")
	}
}

func TestRunRejectsAnInvalidConfiguration(t *testing.T) {
	badAddr := func(key string) string {
		if key == "KARTENN_ADDR" {
			return "no-port"
		}
		return minimalEnv(key)
	}
	for _, cmd := range []string{"serve", "healthcheck"} {
		for name, getenv := range map[string]func(string) string{"bad address": badAddr, "no OIDC": noEnv} {
			if err := run([]string{cmd}, &bytes.Buffer{}, getenv); err == nil {
				t.Errorf("%s with %s: want an error", cmd, name)
			}
		}
	}
}

func TestServeStartsAndStopsOnCancel(t *testing.T) {
	cfg, err := config.Load(minimalEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Addr = freeAddr(t)
	cfg.DataDir = filepath.Join(t.TempDir(), "data")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg) }()

	deadline := time.Now().Add(10 * time.Second)
	for healthcheck(t.Context(), cfg.Addr) != nil {
		select {
		case err := <-done:
			t.Fatalf("serve stopped: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the server did not answer /healthz")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "kartenn.db")); err != nil {
		t.Errorf("database file: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
}

// freeAddr returns a local address with a port nobody listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// Two made-up keys, in standard base64.
const (
	oldKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=" //nolint:gosec // G101: test key
	newKey = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8=" //nolint:gosec // G101: test key
)

func envWith(dataDir string, vars map[string]string) func(string) string {
	return func(key string) string {
		if key == "KARTENN_DATA_DIR" {
			return dataDir
		}
		if v, ok := vars[key]; ok {
			return v
		}
		return minimalEnv(key)
	}
}

func TestRotateKey(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := run([]string{"rotate-key"}, &bytes.Buffer{}, envWith(dir, map[string]string{"KARTENN_ENCRYPTION_KEY": newKey})); err == nil ||
		!strings.Contains(err.Error(), "no database") {
		t.Errorf("rotate-key without database: %v", err)
	}

	// A card sealed by the old key.
	database, err := db.Open(ctx, filepath.Join(dir, "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	var user int64
	if err := database.QueryRowContext(ctx,
		"INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ('Alice', 'https://auth.example.org', 'alice') RETURNING id").Scan(&user); err != nil {
		t.Fatal(err)
	}
	wallets := wallet.NewStore(database, nil)
	if err := wallets.EnsurePersonal(ctx, user); err != nil {
		t.Fatal(err)
	}
	list, err := wallets.List(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, _ := secret.ParseKey(oldKey)
	newBytes, _ := secret.ParseKey(newKey)
	old, _ := secret.NewKeyring(oldBytes)
	if _, err := card.NewStore(database, old, nil).Create(ctx, user, card.Input{
		WalletID: list[0].ID, Kind: card.Loyalty, Brand: "Shop", Number: "1234", BarcodeFormat: "code128",
	}); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"rotate-key"}, &bytes.Buffer{}, envWith(dir, map[string]string{"KARTENN_ENCRYPTION_KEY": newKey})); err == nil ||
		!errors.Is(err, secret.ErrUnknownKey) {
		t.Errorf("rotate-key without the old key: %v, want ErrUnknownKey", err)
	}
	var out bytes.Buffer
	if err := run([]string{"rotate-key"}, &out, envWith(dir, map[string]string{
		"KARTENN_ENCRYPTION_KEY": newKey, "KARTENN_ENCRYPTION_OLD_KEYS": oldKey,
	})); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "codes sealed again: 1,") || strings.Contains(out.String(), newKey) {
		t.Errorf("rotate-key printed %q", out.String())
	}
	current, _ := secret.NewKeyring(newBytes)
	if stale, err := card.NewStore(database, current, nil).CheckKeys(ctx); err != nil || stale != 0 {
		t.Errorf("after the rotation: %d stale, %v", stale, err)
	}
	if err := run([]string{"rotate-key"}, &bytes.Buffer{}, envWith(dir, nil)); err == nil {
		t.Error("rotate-key without key: want an error")
	}
}

func TestServeRefusesCardsWithoutTheirKey(t *testing.T) {
	ctx := t.Context()
	cfg, err := config.Load(minimalEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Addr = freeAddr(t)
	cfg.DataDir = t.TempDir()
	database, err := db.Open(ctx, filepath.Join(cfg.DataDir, "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO users (id, name) VALUES (1, 'Alice');
INSERT INTO wallets (id, name, personal, created_by) VALUES (1, '', TRUE, 1);
INSERT INTO brands (id, name, name_key, color) VALUES (1, 'Shop', 'shop', '#000000');
INSERT INTO cards (wallet_id, kind, brand_id) VALUES (1, 'loyalty', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := serve(ctx, cfg); err == nil || !strings.Contains(err.Error(), "KARTENN_ENCRYPTION_KEY is required") {
		t.Errorf("serve without key: %v", err)
	}
}
