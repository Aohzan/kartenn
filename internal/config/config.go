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
	"time"

	"github.com/Aohzan/kartenn/internal/secret"

	// The time zone database, absent from the distroless image.
	_ "time/tzdata"
)

// DefaultTimeZone is the time zone of the dates shown when
// KARTENN_TIMEZONE is not set.
const DefaultTimeZone = "Europe/Paris"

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
	// TimeZone is the time zone of the dates shown and of the reminders
	// (KARTENN_TIMEZONE, an IANA name, default DefaultTimeZone).
	TimeZone *time.Location
	// OIDC is the OpenID Connect provider users log in with.
	OIDC OIDC
	// EncryptionKey is the master key of the card codes and attachments
	// (KARTENN_ENCRYPTION_KEY, 32 bytes in standard base64), nil when not
	// set: the server then refuses to start once cards exist.
	EncryptionKey []byte
	// OldEncryptionKeys open what earlier keys sealed, during a rotation
	// (KARTENN_ENCRYPTION_OLD_KEYS, comma-separated, optional): rotate-key
	// seals it all again with EncryptionKey.
	OldEncryptionKeys [][]byte
}

// OIDC is the OpenID Connect client registration of the instance. Every
// field but LogoutURL is required: OIDC is the only way to log in until
// passkeys come.
type OIDC struct {
	// Issuer is the provider's issuer URL (KARTENN_OIDC_ISSUER), where
	// /.well-known/openid-configuration is found. https, or http on a
	// loopback host for local development.
	Issuer string
	// ClientID is the client registered at the provider
	// (KARTENN_OIDC_CLIENT_ID).
	ClientID string
	// ClientSecret authenticates the client to the token endpoint with HTTP
	// Basic, client_secret_basic (KARTENN_OIDC_CLIENT_SECRET).
	ClientSecret string
	// LogoutURL is where logout sends the browser to end the session at the
	// provider when its discovery announces no end_session_endpoint
	// (KARTENN_OIDC_LOGOUT_URL, optional). https, or http on a loopback
	// host.
	LogoutURL string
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

	if cfg.TimeZone, err = parseTimeZone(getenv("KARTENN_TIMEZONE")); err != nil {
		errs = append(errs, fmt.Errorf("KARTENN_TIMEZONE: %w", err))
	}

	cfg.OIDC = OIDC{
		Issuer:       getenv("KARTENN_OIDC_ISSUER"),
		ClientID:     getenv("KARTENN_OIDC_CLIENT_ID"),
		ClientSecret: getenv("KARTENN_OIDC_CLIENT_SECRET"),
		LogoutURL:    getenv("KARTENN_OIDC_LOGOUT_URL"),
	}
	switch err := parseIssuer(cfg.OIDC.Issuer); {
	case cfg.OIDC.Issuer == "":
		errs = append(errs, errors.New("KARTENN_OIDC_ISSUER is required"))
	case err != nil:
		errs = append(errs, fmt.Errorf("KARTENN_OIDC_ISSUER: %w", err))
	}
	if cfg.OIDC.ClientID == "" {
		errs = append(errs, errors.New("KARTENN_OIDC_CLIENT_ID is required"))
	}
	if cfg.OIDC.ClientSecret == "" {
		errs = append(errs, errors.New("KARTENN_OIDC_CLIENT_SECRET is required"))
	}
	if cfg.OIDC.LogoutURL != "" {
		if err := parseLogoutURL(cfg.OIDC.LogoutURL); err != nil {
			errs = append(errs, fmt.Errorf("KARTENN_OIDC_LOGOUT_URL: %w", err))
		}
	}

	cfg.EncryptionKey, cfg.OldEncryptionKeys, err = parseKeys(getenv("KARTENN_ENCRYPTION_KEY"), getenv("KARTENN_ENCRYPTION_OLD_KEYS"))
	errs = append(errs, err)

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

// parseIssuer accepts an absolute https URL without credentials, query nor
// fragment, or an http one on a loopback host (a local test provider). The
// issuer is kept as written: the provider must announce the same string.
func parseIssuer(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("not a valid URL")
	}
	shown := u.Redacted()
	switch {
	case u.Host == "":
		return fmt.Errorf("%q: want an absolute URL", shown)
	case u.User != nil, u.RawQuery != "", u.ForceQuery, u.Fragment != "":
		return fmt.Errorf("%q: credentials, query and fragment are not allowed", shown)
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	default:
		return fmt.Errorf("%q: the scheme must be https (http only on localhost)", shown)
	}
}

// parseLogoutURL accepts an absolute https URL without credentials nor
// fragment, or an http one on a loopback host. A query is allowed: it
// usually tells the provider where to go back, such as Authelia's rd.
func parseLogoutURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		// Only the cause: the *url.Error repeats the value, which may hold
		// credentials.
		if urlErr := (*url.Error)(nil); errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("not a valid URL: %w", err)
	}
	shown := u.Redacted()
	switch {
	case u.Host == "":
		return fmt.Errorf("%q: want an absolute URL", shown)
	case u.User != nil, u.Fragment != "":
		return fmt.Errorf("%q: credentials and fragment are not allowed", shown)
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopback(u.Hostname()):
		return nil
	default:
		return fmt.Errorf("%q: the scheme must be https (http only on localhost)", shown)
	}
}

// parseKeys decodes the encryption key and the old ones. The errors never
// repeat a value.
func parseKeys(current, old string) ([]byte, [][]byte, error) {
	var (
		errs    []error
		key     []byte
		oldKeys [][]byte
		err     error
	)
	if current != "" {
		if key, err = secret.ParseKey(current); err != nil {
			errs = append(errs, fmt.Errorf("KARTENN_ENCRYPTION_KEY: %w", err))
		}
	}
	if old != "" {
		if current == "" {
			errs = append(errs, errors.New("KARTENN_ENCRYPTION_OLD_KEYS: set KARTENN_ENCRYPTION_KEY too"))
		}
		seen := map[string]bool{current: true}
		for i, s := range strings.Split(old, ",") {
			s = strings.TrimSpace(s)
			k, err := secret.ParseKey(s)
			switch {
			case err != nil:
				errs = append(errs, fmt.Errorf("KARTENN_ENCRYPTION_OLD_KEYS: key %d: %w", i+1, err))
			case seen[s]:
				errs = append(errs, fmt.Errorf("KARTENN_ENCRYPTION_OLD_KEYS: key %d is given twice, or is KARTENN_ENCRYPTION_KEY", i+1))
			default:
				oldKeys = append(oldKeys, k)
			}
			seen[s] = true
		}
	}
	return key, oldKeys, errors.Join(errs...)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// parseTimeZone loads an IANA time zone, such as Europe/Paris or UTC; empty
// is DefaultTimeZone. "Local" is refused: it would depend on the host.
func parseTimeZone(raw string) (*time.Location, error) {
	if raw == "" {
		raw = DefaultTimeZone
	}
	loc, err := time.LoadLocation(raw)
	if err != nil || raw == "Local" {
		return nil, fmt.Errorf("%q: want an IANA time zone name, such as Europe/Paris", raw)
	}
	return loc, nil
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
