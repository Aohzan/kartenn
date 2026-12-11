// Package config reads the configuration of Kartenn from KARTENN_*
// environment variables and validates it before the server starts.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Config is the validated configuration of the server.
type Config struct {
	// Addr is the listen address (KARTENN_ADDR, default ":8080").
	Addr string
	// DataDir holds the SQLite database and the attachments
	// (KARTENN_DATA_DIR, default "data").
	DataDir string
	// BaseURL is the public URL of the instance, the root of its host,
	// without a trailing slash (KARTENN_BASE_URL, default
	// http://localhost:<port of Addr>).
	BaseURL *url.URL
	// LogLevel is debug, info, warn or error (KARTENN_LOG_LEVEL, default info).
	LogLevel slog.Level
}

// Load reads the configuration through getenv (os.Getenv outside tests) and
// returns every invalid value at once.
func Load(getenv func(string) string) (Config, error) {
	var errs []error
	cfg := Config{
		Addr:    getenv("KARTENN_ADDR"),
		DataDir: getenv("KARTENN_DATA_DIR"),
	}

	if cfg.Addr == "" {
		cfg.Addr = ":8080"
	}
	port, err := parseAddr(cfg.Addr)
	if err != nil {
		errs = append(errs, fmt.Errorf("KARTENN_ADDR: %w", err))
	}

	if cfg.DataDir == "" {
		cfg.DataDir = "data"
	}

	rawURL := getenv("KARTENN_BASE_URL")
	if rawURL == "" && port != "" {
		rawURL = "http://localhost:" + port
	}
	if rawURL != "" {
		if cfg.BaseURL, err = parseBaseURL(rawURL); err != nil {
			errs = append(errs, fmt.Errorf("KARTENN_BASE_URL: %w", err))
		}
	}

	if cfg.LogLevel, err = parseLogLevel(getenv("KARTENN_LOG_LEVEL")); err != nil {
		errs = append(errs, fmt.Errorf("KARTENN_LOG_LEVEL: %w", err))
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, fmt.Errorf("invalid configuration: %w", err)
	}
	return cfg, nil
}

// parseAddr checks a host:port listen address and returns its port.
func parseAddr(addr string) (string, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("%q is not host:port: %w", addr, err)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", fmt.Errorf("%q: the port must be a number from 1 to 65535", addr)
	}
	return port, nil
}

// parseBaseURL accepts an absolute http or https URL of the root of a host,
// without credentials, path, query nor fragment.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// The parse error repeats the value, which may hold credentials.
		return nil, errors.New("not a valid URL")
	}
	shown := u.Redacted()
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return nil, fmt.Errorf("%q: the scheme must be http or https", shown)
	case u.Host == "":
		return nil, fmt.Errorf("%q: the host is missing", shown)
	case u.User != nil, u.RawQuery != "", u.ForceQuery, u.Fragment != "":
		return nil, fmt.Errorf("%q: credentials, query and fragment are not allowed", shown)
	case u.Path != "" && u.Path != "/":
		return nil, fmt.Errorf("%q: Kartenn is served at the root of its host, without a path", shown)
	}
	u.Path = ""
	return u, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(raw) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("%q: use debug, info, warn or error", raw)
	}
}
