// Command kartenn serves the Kartenn web application.
//
// Subcommands: serve (default), healthcheck (used by the container
// HEALTHCHECK, as the image has no shell nor curl), rotate-key (seals the
// card codes again with KARTENN_ENCRYPTION_KEY) and version.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/auth"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/config"
	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/mcpserver"
	"github.com/Aohzan/kartenn/internal/notify"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
	"github.com/Aohzan/kartenn/internal/web"
)

// version is set at build time with -ldflags "-X main.version=<version>".
var version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "kartenn:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer, getenv func(string) string) error {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	if cmd == "version" {
		_, err := fmt.Fprintln(stdout, version)
		return err
	}
	if cmd != "serve" && cmd != "healthcheck" && cmd != "rotate-key" {
		return fmt.Errorf("unknown command %q (serve, healthcheck, rotate-key, version)", cmd)
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	switch cmd {
	case "healthcheck":
		return healthcheck(context.Background(), cfg.Addr)
	case "rotate-key":
		return rotateKey(context.Background(), cfg, stdout)
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, cfg)
}

// serve opens and migrates the database, then listens on cfg.Addr until ctx
// is done, and drains the open requests.
func serve(ctx context.Context, cfg config.Config) (err error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return fmt.Errorf("data folder: %w", err)
	}
	database, err := db.Open(ctx, filepath.Join(cfg.DataDir, "kartenn.db"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, database.Close()) }()
	if err := db.Migrate(ctx, database); err != nil {
		return err
	}
	keys, err := keyring(cfg)
	if err != nil {
		return err
	}
	cards := card.NewStore(database, keys, nil).WithFiles(attachmentsDir(cfg))
	stale, err := cards.CheckKeys(ctx)
	if err != nil {
		return err
	}
	devices := notify.NewStore(database, keys, nil)
	stalePush, err := devices.CheckKeys(ctx)
	if err != nil {
		return err
	}
	stale += stalePush
	switch {
	case keys == nil:
		slog.Warn("KARTENN_ENCRYPTION_KEY is not set: cards cannot be created")
	case stale > 0:
		slog.Warn("card codes, attachments or push keys are sealed by an old key: run kartenn rotate-key", "count", stale)
	}
	var push *notify.Push
	if keys != nil {
		// The VAPID key is created at the first start.
		if push, err = notify.NewPush(ctx, devices, notify.PushOptions{BaseURL: cfg.BaseURL}); err != nil {
			return err
		}
	}
	if swept, err := cards.SweepFiles(ctx); err != nil {
		return err
	} else if swept > 0 {
		slog.Info("stray attachment files removed", "count", swept)
	}
	bundle, err := i18n.Load()
	if err != nil {
		return err
	}
	if push != nil {
		reminders := notify.NewReminders(push, notify.RemindersOptions{I18n: bundle, TimeZone: cfg.TimeZone})
		// Not cancelled by the signal: a run goes on while the server shuts
		// down, and is cancelled after (this defer runs after
		// srv.Shutdown). Its claims not delivered are then released.
		remindersCtx, stopReminders := context.WithCancel(context.WithoutCancel(ctx))
		done := make(chan struct{})
		go func() {
			defer close(done)
			reminders.Run(remindersCtx)
		}()
		defer func() {
			stopReminders()
			<-done
		}()
	}
	oidc, err := auth.NewOIDC(auth.OIDCConfig{
		Issuer:       cfg.OIDC.Issuer,
		ClientID:     cfg.OIDC.ClientID,
		ClientSecret: cfg.OIDC.ClientSecret,
		RedirectURL:  cfg.BaseURL.JoinPath("/auth/callback").String(),
		// Only used when the provider announces an end_session_endpoint.
		PostLogoutRedirectURL: cfg.BaseURL.JoinPath("/login").String(),
		// Only used when the provider announces none.
		FallbackLogoutURL: cfg.OIDC.LogoutURL,
	})
	if err != nil {
		return err
	}
	apiKeys := apikey.NewStore(database, nil)
	wallets := wallet.NewStore(database, nil)
	catalogs := catalog.NewStore(database, nil)
	mcp, err := mcpserver.New(mcpserver.Options{
		Version: version, BaseURL: cfg.BaseURL, Keys: apiKeys, Wallets: wallets, Cards: cards, Catalog: catalogs,
		TimeZone: cfg.TimeZone,
	})
	if err != nil {
		return err
	}
	app, err := web.New(web.Options{
		Version: version,
		BaseURL: cfg.BaseURL,
		I18n:    bundle,
		DB:      database,
		Users:   auth.NewStore(database, nil),
		Wallets: wallets,
		Catalog: catalogs,
		APIKeys: apiKeys,
		MCP:     mcp.Handler(),
		Cards:   cards,
		// The dates shown, as the days of the expiry reminders.
		TimeZone: cfg.TimeZone,
		OIDC:     oidc,
		Push:     push,
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		// Room for attachment downloads on a slow mobile network; a handler
		// that needs more extends its own deadline (http.ResponseController).
		WriteTimeout: 2 * time.Minute,
		IdleTimeout:  2 * time.Minute,
	}

	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.Addr, "base_url", cfg.BaseURL.String(), "version", version)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// rotateKey seals again with KARTENN_ENCRYPTION_KEY the codes and push keys
// that the keys of KARTENN_ENCRYPTION_OLD_KEYS sealed. It runs next to the server, which
// reads both until the old keys are removed.
func rotateKey(ctx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	if cfg.EncryptionKey == nil {
		return errors.New("rotate-key: set KARTENN_ENCRYPTION_KEY to the new key, and KARTENN_ENCRYPTION_OLD_KEYS to the old ones")
	}
	path := filepath.Join(cfg.DataDir, "kartenn.db")
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("rotate-key: no database: %w", err)
	}
	database, err := db.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, database.Close()) }()
	if err := db.Migrate(ctx, database); err != nil {
		return err
	}
	keys, err := keyring(cfg)
	if err != nil {
		return err
	}
	r, err := card.NewStore(database, keys, nil).WithFiles(attachmentsDir(cfg)).RotateKey(ctx)
	if err != nil {
		return fmt.Errorf("rotate-key: %w", err)
	}
	pushKeys, err := notify.NewStore(database, keys, nil).RotateKey(ctx)
	if err != nil {
		return fmt.Errorf("rotate-key: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "Key %s: codes sealed again: %d, number HMACs computed again: %d, attachments sealed again: %d, push keys sealed again: %d.\n"+
		"KARTENN_ENCRYPTION_OLD_KEYS may now be removed.\n", keys.Current(), r.Codes, r.Numbers, r.Files, pushKeys)
	return err
}

// attachmentsDir is the directory of the attachments of the cards.
func attachmentsDir(cfg config.Config) string {
	return filepath.Join(cfg.DataDir, "attachments")
}

// keyring returns the keys of the card codes, nil without
// KARTENN_ENCRYPTION_KEY.
func keyring(cfg config.Config) (*secret.Keyring, error) {
	if cfg.EncryptionKey == nil {
		return nil, nil
	}
	return secret.NewKeyring(cfg.EncryptionKey, cfg.OldEncryptionKeys...)
}

// healthcheck asks the local server's /healthz and fails unless it answers 200.
func healthcheck(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid KARTENN_ADDR %q: %w", addr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	url := "http://" + net.JoinHostPort(host, port) + "/healthz"
	// The URL is this server's own address (KARTENN_ADDR), not user input.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil) //nolint:gosec // G704: own address
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: own address
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return nil
}
