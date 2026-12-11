package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/config"
)

func noEnv(string) string { return "" }

func TestHealthz(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if body := rec.Body.String(); body != "ok\n" {
		t.Fatalf("body = %q, want %q", body, "ok\n")
	}
}

func TestHealthzRejectsOtherMethods(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/healthz", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHealthcheck(t *testing.T) {
	healthy := httptest.NewServer(newHandler())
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
		return ""
	}
	for _, cmd := range []string{"serve", "healthcheck"} {
		if err := run([]string{cmd}, &bytes.Buffer{}, badAddr); err == nil {
			t.Errorf("%s: want an error", cmd)
		}
	}
}

func TestServeStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	cfg, err := config.Load(noEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Addr = "127.0.0.1:0"
	go func() { done <- serve(ctx, cfg) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
}
