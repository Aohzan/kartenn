// Package apikey keeps the API keys of the users, which authenticate the
// calls of an AI assistant to the MCP server, and the log of these calls.
//
// A key reads ktn_<prefix>_<secret>. It is shown once, at its creation:
// the database keeps its prefix, which finds the row, and the SHA-256 of
// its secret. A key is read-only unless allowed to write, acts as its user
// on the wallets they belong to, and stops working once revoked or once
// its user is disabled.
package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// Scheme starts every key, so that a leaked one is easy to recognize.
	Scheme = "ktn"
	// prefixBytes is the size of the random prefix, in bytes: 8 hex digits.
	prefixBytes = 4
	// secretLength is the length of the secret, rand.Text: 26 characters of
	// base32, 130 bits.
	secretLength = 26
	// MaxName bounds the name of a key, in characters.
	MaxName = 50
	// MaxKeys bounds the keys of a user that are not revoked.
	MaxKeys = 20
	// touchEvery limits the writes of last_used_at: at most one a minute
	// per key.
	touchEvery = time.Minute
	// LogRetention is how long the calls stay in the log.
	LogRetention = 90 * 24 * time.Hour
	// pruneEvery spaces the deletions of the old calls.
	pruneEvery = time.Hour
	// createAttempts bounds the draws of a prefix that is taken already.
	createAttempts = 3
)

var (
	// ErrNotFound means that the key is not one of the user's, or is
	// revoked already.
	ErrNotFound = errors.New("api key not found")
	// ErrInvalidName means that the name is empty, too long or has control
	// or format characters.
	ErrInvalidName = errors.New("invalid api key name")
	// ErrTooMany means that the user has MaxKeys keys already.
	ErrTooMany = errors.New("too many api keys")
	// ErrInvalidKey means that the key is malformed, unknown or revoked, or
	// that its user is disabled.
	ErrInvalidKey = errors.New("invalid api key")
)

// Key is an API key, without its secret.
type Key struct {
	ID     int64
	UserID int64
	Name   string
	// Prefix identifies the key in the settings: ktn_<prefix>_….
	Prefix    string
	CanWrite  bool
	CreatedAt time.Time
	// LastUsedAt is zero for a key never used; it moves at most once a
	// minute.
	LastUsedAt time.Time
}

// Outcome is how a call ended.
type Outcome string

// Outcomes of the calls.
const (
	OK Outcome = "ok"
	// Preview is a destructive tool called without confirm: it described
	// what it would do, and did nothing.
	Preview Outcome = "preview"
	// Denied is a read-only key calling a write tool.
	Denied Outcome = "denied"
	Error  Outcome = "error"
)

// Outcomes lists the outcomes, for the tests of the messages.
var Outcomes = []Outcome{OK, Preview, Denied, Error}

// Call is a call made with a key, as the log keeps it: never its
// arguments, which may hold the codes of a card.
type Call struct {
	KeyID int64
	// KeyName is the name of the key, filled by Calls.
	KeyName string
	Tool    string
	// CardID is the card the call was about, 0 for none.
	CardID  int64
	Outcome Outcome
	// Error is the message of an error, which never holds a code.
	Error     string
	CreatedAt time.Time
}

// Store keeps the keys and the log in the database.
type Store struct {
	db  *sql.DB
	now func() time.Time
	// prefix draws the prefix of a key; the tests replace it.
	prefix func() string

	// prunedAt is the last deletion of the old calls, by this process.
	pruneMu  sync.Mutex
	prunedAt time.Time
}

// NewStore returns a store on db; now is the clock, nil for time.Now.
func NewStore(db *sql.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now, prefix: randomPrefix}
}

// CleanName trims the name of a key and checks it: 1 to MaxName
// characters, without control nor format characters.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxName ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return "", ErrInvalidName
	}
	return name, nil
}

// Create creates a key of the user, and returns it with its full value,
// which is never readable again.
func (s *Store) Create(ctx context.Context, userID int64, name string, canWrite bool) (Key, string, error) {
	name, err := CleanName(name)
	if err != nil {
		return Key{}, "", err
	}
	k := Key{UserID: userID, Name: name, CanWrite: canWrite, CreatedAt: s.now().UTC()}
	// A prefix drawn twice is unlikely (32 bits) but possible: draw again.
	for attempt := 1; ; attempt++ {
		var secret string
		secret, err = s.insert(ctx, &k)
		if err == nil {
			return k, Scheme + "_" + k.Prefix + "_" + secret, nil
		}
		if !isUnique(err) || attempt == createAttempts {
			return Key{}, "", err
		}
	}
}

// insert draws the prefix and the secret of a key and stores it.
func (s *Store) insert(ctx context.Context, k *Key) (string, error) {
	prefix, secret := s.prefix(), rand.Text()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		// The user's row serializes the creations of their keys.
		if _, err := tx.ExecContext(ctx, "UPDATE users SET id = id WHERE id = $1", k.UserID); err != nil {
			return fmt.Errorf("lock user: %w", err)
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM api_keys WHERE user_id = $1 AND revoked_at IS NULL",
			k.UserID).Scan(&n); err != nil {
			return fmt.Errorf("count api keys: %w", err)
		}
		if n >= MaxKeys {
			return ErrTooMany
		}
		return tx.QueryRowContext(ctx, `INSERT INTO api_keys (user_id, name, prefix, secret_hash, can_write, created_at)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			k.UserID, k.Name, prefix, hashSecret(secret), k.CanWrite, k.CreatedAt).Scan(&k.ID)
	})
	if err != nil {
		return "", err
	}
	k.Prefix = prefix
	return secret, nil
}

func randomPrefix() string {
	b := make([]byte, prefixBytes)
	_, _ = rand.Read(b) // never fails, see crypto/rand
	return hex.EncodeToString(b)
}

// isUnique tells whether err is the violation of a unique constraint, in
// SQLite or PostgreSQL.
func isUnique(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "SQLSTATE 23505")
}

// List returns the keys of the user that are not revoked, newest first.
func (s *Store) List(ctx context.Context, userID int64) ([]Key, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, prefix, can_write, created_at, last_used_at
FROM api_keys WHERE user_id = $1 AND revoked_at IS NULL ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var keys []Key
	for rows.Next() {
		var (
			k    Key
			used sql.NullTime
		)
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CanWrite, &k.CreatedAt, &used); err != nil {
			return nil, fmt.Errorf("list api keys: %w", err)
		}
		k.LastUsedAt = used.Time
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// Revoke revokes a key of the user: it stops working at once. The key
// keeps its row, for the log of its calls.
func (s *Store) Revoke(ctx context.Context, userID, keyID int64) error {
	res, err := s.db.ExecContext(ctx, "UPDATE api_keys SET revoked_at = $1 WHERE id = $2 AND user_id = $3 AND revoked_at IS NULL",
		s.now().UTC(), keyID, userID)
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// parse splits a key into its prefix and its secret.
func parse(raw string) (prefix, secret string, ok bool) {
	rest, ok := strings.CutPrefix(raw, Scheme+"_")
	if !ok {
		return "", "", false
	}
	prefix, secret, ok = strings.Cut(rest, "_")
	if !ok || len(prefix) != 2*prefixBytes || len(secret) != secretLength {
		return "", "", false
	}
	if _, err := hex.DecodeString(prefix); err != nil || strings.ToLower(prefix) != prefix {
		return "", "", false
	}
	return prefix, secret, true
}

// Authenticate returns the key of a full value: ErrInvalidKey when it is
// malformed, unknown or revoked, or when its user is disabled. It records
// the use of the key, at most once a minute, and drops the calls older
// than LogRetention, of every key, at most once an hour.
func (s *Store) Authenticate(ctx context.Context, raw string) (Key, error) {
	k, err := s.Lookup(ctx, raw)
	if err != nil {
		return Key{}, err
	}
	now := s.now().UTC()
	if k.LastUsedAt.IsZero() || now.Sub(k.LastUsedAt) >= touchEvery {
		if _, err := s.db.ExecContext(ctx, "UPDATE api_keys SET last_used_at = $1 WHERE id = $2", now, k.ID); err != nil {
			return Key{}, fmt.Errorf("touch api key: %w", err)
		}
		k.LastUsedAt = now
	}
	if err := s.prune(ctx, now); err != nil {
		return Key{}, err
	}
	return k, nil
}

// prune drops the calls older than LogRetention, revoked keys included, at
// most once every pruneEvery in this process.
func (s *Store) prune(ctx context.Context, now time.Time) error {
	s.pruneMu.Lock()
	defer s.pruneMu.Unlock()
	if !s.prunedAt.IsZero() && now.Sub(s.prunedAt) < pruneEvery {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM api_call_log WHERE created_at < $1", now.Add(-LogRetention)); err != nil {
		return fmt.Errorf("prune api calls: %w", err)
	}
	s.prunedAt = now
	return nil
}

// Lookup returns the key of a full value, as Authenticate does, without
// recording its use.
func (s *Store) Lookup(ctx context.Context, raw string) (Key, error) {
	prefix, secret, ok := parse(raw)
	if !ok {
		return Key{}, ErrInvalidKey
	}
	var (
		k    Key
		hash []byte
		used sql.NullTime
	)
	err := s.db.QueryRowContext(ctx, `SELECT k.id, k.user_id, k.name, k.prefix, k.can_write, k.created_at, k.last_used_at, k.secret_hash
FROM api_keys k JOIN users u ON u.id = k.user_id
WHERE k.prefix = $1 AND k.revoked_at IS NULL AND u.disabled_at IS NULL`, prefix).
		Scan(&k.ID, &k.UserID, &k.Name, &k.Prefix, &k.CanWrite, &k.CreatedAt, &used, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Key{}, ErrInvalidKey
	}
	if err != nil {
		return Key{}, fmt.Errorf("read api key: %w", err)
	}
	if subtle.ConstantTimeCompare(hash, hashSecret(secret)) != 1 {
		return Key{}, ErrInvalidKey
	}
	k.LastUsedAt = used.Time
	return k, nil
}

// Log records a call made with a key. A card that does not exist, or no
// longer does, is logged as no card.
func (s *Store) Log(ctx context.Context, c Call) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_call_log (key_id, tool, card_id, outcome, error, created_at)
SELECT $1, $2, (SELECT id FROM cards WHERE id = $3), $4, $5, $6`,
		c.KeyID, c.Tool, c.CardID, c.Outcome, c.Error, s.now().UTC())
	if err != nil {
		return fmt.Errorf("log api call: %w", err)
	}
	return nil
}

// CountCalls counts the calls of a tool with a key since a time that did
// not fail nor were denied.
func (s *Store) CountCalls(ctx context.Context, keyID int64, tool string, since time.Time) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM api_call_log
WHERE key_id = $1 AND tool = $2 AND created_at >= $3 AND outcome IN ($4, $5)`,
		keyID, tool, since.UTC(), OK, Preview).Scan(&n); err != nil {
		return 0, fmt.Errorf("count api calls: %w", err)
	}
	return n, nil
}

// Calls returns the latest calls made with the keys of the user, revoked
// ones included, newest first: at most limit.
func (s *Store) Calls(ctx context.Context, userID int64, limit int) ([]Call, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.key_id, k.name, c.tool, coalesce(c.card_id, 0), c.outcome, c.error, c.created_at
FROM api_call_log c JOIN api_keys k ON k.id = c.key_id
WHERE k.user_id = $1
ORDER BY c.created_at DESC, c.id DESC
LIMIT $2`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list api calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var calls []Call
	for rows.Next() {
		var c Call
		if err := rows.Scan(&c.KeyID, &c.KeyName, &c.Tool, &c.CardID, &c.Outcome, &c.Error, &c.CreatedAt); err != nil {
			return nil, fmt.Errorf("list api calls: %w", err)
		}
		calls = append(calls, c)
	}
	return calls, rows.Err()
}

func hashSecret(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// tx runs fn in a transaction, committed when fn returns no error.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
