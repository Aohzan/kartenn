package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// SessionTTL is how long a session lives without being used.
	SessionTTL = 30 * 24 * time.Hour
	// renewEvery limits the sliding renewal to one write a day per session.
	renewEvery = 24 * time.Hour
	// maxUserAgent bounds the user agent kept with a session, in bytes.
	maxUserAgent = 256
)

var (
	// ErrDisabled means that the account exists but is disabled.
	ErrDisabled = errors.New("account disabled")
	// ErrNoSession means that the session token is unknown or expired, or
	// that its user is disabled.
	ErrNoSession = errors.New("no session")
)

// User is an account of the instance.
type User struct {
	ID    int64
	Email string
	Name  string
	// Locale is the user's language setting, empty to follow the browser.
	Locale string
}

// Session is a logged in browser.
type Session struct {
	// Hash is the SHA-256 of the token, the key of sessions.id_hash.
	Hash    []byte
	User    User
	Expires time.Time
	// Renewed tells that Expires moved: the cookie must be sent again.
	Renewed bool
}

// Store keeps the users and their sessions in the database.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// NewStore returns a store on db; now is the clock, nil for time.Now.
func NewStore(db *sql.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

// UpsertUser creates the user of an OIDC identity at its first login, or
// updates its email and name, and returns it. A disabled user gets
// ErrDisabled.
func (s *Store) UpsertUser(ctx context.Context, id Identity) (User, error) {
	var (
		u        User
		email    sql.NullString
		locale   sql.NullString
		disabled sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, `INSERT INTO users (oidc_issuer, oidc_sub, email, name)
VALUES ($1, $2, $3, $4)
ON CONFLICT (oidc_issuer, oidc_sub) DO UPDATE SET email = excluded.email, name = excluded.name
RETURNING id, email, name, locale, disabled_at`,
		id.Issuer, id.Subject, sql.NullString{String: id.Email, Valid: id.Email != ""}, id.Name,
	).Scan(&u.ID, &email, &u.Name, &locale, &disabled)
	if err != nil {
		return User{}, fmt.Errorf("save user: %w", err)
	}
	if disabled.Valid {
		return User{}, ErrDisabled
	}
	u.Email, u.Locale = email.String, locale.String
	return u, nil
}

// CreateSession opens a session for the user and returns its token, to be
// sent to the browser only: the database keeps its SHA-256. It also removes
// the expired sessions.
func (s *Store) CreateSession(ctx context.Context, userID int64, userAgent string) (string, error) {
	now := s.now().UTC()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= $1", now); err != nil {
		return "", fmt.Errorf("remove expired sessions: %w", err)
	}
	token := randomToken()
	_, err := s.db.ExecContext(ctx,
		"INSERT INTO sessions (id_hash, user_id, expires_at, user_agent, created_at) VALUES ($1, $2, $3, $4, $5)",
		hashToken(token), userID, expiry(now), truncate(userAgent, maxUserAgent), now)
	if err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	return token, nil
}

// Authenticate returns the session of a token, and pushes its expiry back
// to SessionTTL from now once a day: a session ends after SessionTTL
// without use. An unknown or expired token, or a disabled user, gets
// ErrNoSession.
func (s *Store) Authenticate(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrNoSession
	}
	now := s.now().UTC()
	var (
		sess   Session
		email  sql.NullString
		locale sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.email, u.name, u.locale, s.expires_at
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.id_hash = $1 AND s.expires_at > $2 AND u.disabled_at IS NULL`,
		hashToken(token), now,
	).Scan(&sess.User.ID, &email, &sess.User.Name, &locale, &sess.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, fmt.Errorf("read session: %w", err)
	}
	sess.User.Email, sess.User.Locale = email.String, locale.String
	sess.Hash = hashToken(token)

	if next := expiry(now); next.Sub(sess.Expires) >= renewEvery {
		if _, err := s.db.ExecContext(ctx, "UPDATE sessions SET expires_at = $1 WHERE id_hash = $2", next, hashToken(token)); err != nil {
			return Session{}, fmt.Errorf("renew session: %w", err)
		}
		sess.Expires, sess.Renewed = next, true
	}
	return sess, nil
}

// DeleteSession ends the session of a token; an unknown token is no error.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = $1", hashToken(token)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// SetLocale records the language of a user, a tag of the catalogs; empty
// clears it (NULL): the pages then follow the browser.
func (s *Store) SetLocale(ctx context.Context, userID int64, locale string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE users SET locale = NULLIF($1, '') WHERE id = $2", locale, userID); err != nil {
		return fmt.Errorf("set locale: %w", err)
	}
	return nil
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// expiry is the end of a session used at now, to the second.
func expiry(now time.Time) time.Time {
	return now.Add(SessionTTL).Truncate(time.Second)
}

// truncate cuts s to at most n bytes of valid UTF-8: the bytes of a
// character cut in two are dropped.
func truncate(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}
