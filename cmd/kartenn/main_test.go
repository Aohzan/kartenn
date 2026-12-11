package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/config"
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
