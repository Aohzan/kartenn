// Package notify sends the notifications of Kartenn through Web Push: it
// keeps the VAPID key of the instance and the subscriptions of the users'
// devices, their keys sealed with KARTENN_ENCRYPTION_KEY like the card
// codes.
package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/webpush"
)

// MaxDevices is how many devices of a user receive notifications: a new
// one beyond replaces the one subscribed or refreshed the longest ago.
const MaxDevices = 10

// FailingFor is how long a device whose push service refuses every message
// is kept: it is then deleted.
const FailingFor = 7 * 24 * time.Hour

// Limits of the descriptions of a device, in bytes.
const (
	maxLang      = 16
	maxUserAgent = 256
)

// Purposes of the ciphertexts.
const (
	purposeVAPID  = "push.vapid"
	purposeP256DH = "push.p256dh"
	purposeAuth   = "push.auth"
)

var (
	// ErrNotFound means that the user has no such device.
	ErrNotFound = errors.New("push subscription not found")
	// ErrNoKey means that KARTENN_ENCRYPTION_KEY is not set: the keys of
	// the devices cannot be sealed.
	ErrNoKey = errors.New("KARTENN_ENCRYPTION_KEY is not set")
)

// devicePurpose binds a key of a device to its endpoint, unique and never
// changed: a ciphertext copied to another row does not open.
func devicePurpose(purpose, endpoint string) string {
	return purpose + "\x00" + endpoint
}

// Device is a device of a user that receives notifications.
type Device struct {
	ID     int64
	UserID int64
	// Lang is the language of the device's pages when it subscribed.
	Lang string
	Sub  webpush.Subscription
}

// Store keeps the VAPID key and the devices.
type Store struct {
	db   *sql.DB
	keys *secret.Keyring
	now  func() time.Time
}

// NewStore returns a store on db; keys seal the keys, nil when
// KARTENN_ENCRYPTION_KEY is not set; now is the clock, nil for time.Now.
func NewStore(db *sql.DB, keys *secret.Keyring, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, keys: keys, now: now}
}

// Enabled tells whether devices can subscribe: the encryption key is set.
func (s *Store) Enabled() bool { return s.keys != nil }

// VAPID returns the VAPID key of the instance, created at the first call.
// Two instances starting together agree on one.
func (s *Store) VAPID(ctx context.Context) (*webpush.Key, error) {
	if s.keys == nil {
		return nil, ErrNoKey
	}
	key, err := webpush.GenerateKey()
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO push_vapid (id, private_key_enc, created_at) VALUES (1, $1, $2)
ON CONFLICT DO NOTHING`, s.keys.Seal(purposeVAPID, key.Bytes()), s.now().UTC())
	if err != nil {
		return nil, fmt.Errorf("create the VAPID key: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		slog.InfoContext(ctx, "VAPID key created")
		return key, nil
	}
	var enc []byte
	if err := s.db.QueryRowContext(ctx, "SELECT private_key_enc FROM push_vapid WHERE id = 1").Scan(&enc); err != nil {
		return nil, fmt.Errorf("read the VAPID key: %w", err)
	}
	raw, err := s.keys.Open(purposeVAPID, enc)
	if err != nil {
		return nil, fmt.Errorf("open the VAPID key: %w", err)
	}
	return webpush.ParseKey(raw)
}

// Subscribe records a device of the user for their session (its hash,
// sessions.id_hash), or refreshes it: the device goes with the session. A
// device of another user moves to this one: the browser is theirs now.
// Beyond MaxDevices, the device refreshed the longest ago is dropped.
func (s *Store) Subscribe(ctx context.Context, userID int64, session []byte, sub webpush.Subscription, lang, userAgent string) (int64, error) {
	if s.keys == nil {
		return 0, ErrNoKey
	}
	if err := webpush.CheckEndpoint(sub.Endpoint); err != nil {
		return 0, err
	}
	if err := sub.Check(); err != nil {
		return 0, err
	}
	lang, userAgent = cleanLang(lang), truncate(userAgent, maxUserAgent)
	var id, previous int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT user_id FROM push_subs WHERE endpoint = $1", sub.Endpoint).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := s.now().UTC()
		err = tx.QueryRowContext(ctx, `INSERT INTO push_subs (user_id, session_hash, endpoint, p256dh_enc, auth_enc, lang, user_agent, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
ON CONFLICT (endpoint) DO UPDATE SET user_id = excluded.user_id, session_hash = excluded.session_hash,
    p256dh_enc = excluded.p256dh_enc, auth_enc = excluded.auth_enc, lang = excluded.lang,
    user_agent = excluded.user_agent, updated_at = excluded.updated_at
RETURNING id`, userID, session, sub.Endpoint,
			s.keys.Seal(devicePurpose(purposeP256DH, sub.Endpoint), sub.P256DH),
			s.keys.Seal(devicePurpose(purposeAuth, sub.Endpoint), sub.Auth),
			lang, userAgent, now).Scan(&id)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM push_subs WHERE user_id = $1 AND id NOT IN (
    SELECT id FROM push_subs WHERE user_id = $1 ORDER BY updated_at DESC, id DESC LIMIT $2)`, userID, MaxDevices)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("subscribe: %w", err)
	}
	if previous != 0 && previous != userID {
		slog.InfoContext(ctx, "push device moved to another user", "device", id, "from_user", previous, "user", userID)
	}
	return id, nil
}

// Unsubscribe deletes the device of the user with that endpoint, and
// returns its id. ErrNotFound when the user has none: another user's
// device is not theirs to delete.
func (s *Store) Unsubscribe(ctx context.Context, userID int64, endpoint string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, "DELETE FROM push_subs WHERE endpoint = $1 AND user_id = $2 RETURNING id",
		endpoint, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("unsubscribe: %w", err)
	}
	return id, nil
}

// Forget deletes a device that the push service no longer knows.
func (s *Store) Forget(ctx context.Context, d Device) error {
	// The endpoint too: the row may have been deleted and its id reused.
	if _, err := s.db.ExecContext(ctx, "DELETE FROM push_subs WHERE id = $1 AND endpoint = $2", d.ID, d.Sub.Endpoint); err != nil {
		return fmt.Errorf("forget device %d: %w", d.ID, err)
	}
	return nil
}

// Delivered records that the push service accepted a message for the
// device.
func (s *Store) Delivered(ctx context.Context, d Device) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_subs SET failures = 0, failing_since = NULL, last_success_at = $1
WHERE id = $2 AND endpoint = $3`, s.now().UTC(), d.ID, d.Sub.Endpoint)
	if err != nil {
		return fmt.Errorf("device %d: %w", d.ID, err)
	}
	return nil
}

// Failed records that the push service refused a message for the device,
// or could not be reached, and deletes a device failing for FailingFor.
// It tells whether the device was deleted.
func (s *Store) Failed(ctx context.Context, d Device) (deleted bool, err error) {
	now := s.now().UTC()
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var since time.Time
		err := tx.QueryRowContext(ctx, `UPDATE push_subs SET failures = failures + 1, failing_since = COALESCE(failing_since, $1)
WHERE id = $2 AND endpoint = $3 RETURNING failing_since`, now, d.ID, d.Sub.Endpoint).Scan(&since)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil || now.Sub(since) < FailingFor {
			return err
		}
		deleted = true
		_, err = tx.ExecContext(ctx, "DELETE FROM push_subs WHERE id = $1", d.ID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("device %d: %w", d.ID, err)
	}
	return deleted, nil
}

const deviceColumns = "p.id, p.user_id, p.endpoint, p.p256dh_enc, p.auth_enc, p.lang"

// Device returns the device of the user with that endpoint.
func (s *Store) Device(ctx context.Context, userID int64, endpoint string) (Device, error) {
	d, err := s.scanDevice(s.db.QueryRowContext(ctx, "SELECT "+deviceColumns+" FROM push_subs p WHERE p.endpoint = $1 AND p.user_id = $2",
		endpoint, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	return d, err
}

// Devices returns the devices of the user that receive notifications,
// oldest first: those whose session lasts, of a user not disabled. A
// device whose keys do not open is logged and skipped.
func (s *Store) Devices(ctx context.Context, userID int64) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+deviceColumns+` FROM push_subs p
JOIN sessions s ON s.id_hash = p.session_hash
JOIN users u ON u.id = p.user_id
WHERE p.user_id = $1 AND s.expires_at > $2 AND u.disabled_at IS NULL
ORDER BY p.id`, userID, s.now().UTC())
	if err != nil {
		return nil, fmt.Errorf("list devices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var devices []Device
	for rows.Next() {
		d, err := s.scanDevice(rows)
		var unreadable *unreadableError
		if errors.As(err, &unreadable) {
			slog.ErrorContext(ctx, "push device skipped", "device", unreadable.id, "user", userID, "error", unreadable.err)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list devices: %w", err)
		}
		devices = append(devices, d)
	}
	return devices, rows.Err()
}

// unreadableError is a device whose keys do not open.
type unreadableError struct {
	id  int64
	err error
}

func (e *unreadableError) Error() string { return fmt.Sprintf("device %d: %v", e.id, e.err) }
func (e *unreadableError) Unwrap() error { return e.err }

type scanner interface{ Scan(dest ...any) error }

// scanDevice reads a row of deviceColumns and opens its keys.
func (s *Store) scanDevice(row scanner) (Device, error) {
	var (
		d         Device
		pub, auth []byte
	)
	if err := row.Scan(&d.ID, &d.UserID, &d.Sub.Endpoint, &pub, &auth, &d.Lang); err != nil {
		return Device{}, err
	}
	if s.keys == nil {
		return Device{}, ErrNoKey
	}
	var err error
	if d.Sub.P256DH, err = s.keys.Open(devicePurpose(purposeP256DH, d.Sub.Endpoint), pub); err != nil {
		return Device{}, &unreadableError{d.ID, err}
	}
	if d.Sub.Auth, err = s.keys.Open(devicePurpose(purposeAuth, d.Sub.Endpoint), auth); err != nil {
		return Device{}, &unreadableError{d.ID, err}
	}
	return d, nil
}

// CheckKeys checks at startup that the keyring opens the VAPID key and the
// keys of the devices, and returns how many an older key sealed, which
// rotate-key seals again. Without a keyring, there is nothing to check:
// the devices then receive nothing.
func (s *Store) CheckKeys(ctx context.Context) (stale int, err error) {
	if s.keys == nil {
		return 0, nil
	}
	unknown := map[secret.ID]bool{}
	err = s.eachSealed(ctx, s.db, func(at sealed, enc []byte) error {
		id, _ := secret.KeyOf(enc)
		switch {
		case !s.keys.Knows(id) && at.table == "push_subs":
			// The device receives nothing; it subscribes again from its
			// settings page.
			slog.WarnContext(ctx, "push device sealed by an unknown key, skipped", "device", at.id, "key", id.String())
		case !s.keys.Knows(id):
			unknown[id] = true
		case id != s.keys.Current():
			stale++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if len(unknown) > 0 {
		ids := make([]string, 0, len(unknown))
		for id := range unknown {
			ids = append(ids, id.String())
		}
		return 0, fmt.Errorf("the VAPID key was sealed by key %s, neither KARTENN_ENCRYPTION_KEY nor one of KARTENN_ENCRYPTION_OLD_KEYS", strings.Join(ids, ", "))
	}
	return stale, nil
}

// RotateKey seals again with the current key what an older key sealed, in
// one transaction, and returns how many it sealed again. A key of a device
// that does not open is logged and left as it is: the device receives
// nothing until it subscribes again.
func (s *Store) RotateKey(ctx context.Context) (int, error) {
	if s.keys == nil {
		return 0, ErrNoKey
	}
	var n int
	err := s.tx(ctx, func(tx *sql.Tx) error {
		type change struct {
			at  sealed
			enc []byte
		}
		var changes []change
		// Read everything first: the rows stay closed while writing.
		err := s.eachSealed(ctx, tx, func(at sealed, enc []byte) error {
			if id, _ := secret.KeyOf(enc); id == s.keys.Current() {
				return nil
			}
			plain, err := s.keys.Open(at.purpose, enc)
			if err != nil && at.table == "push_subs" {
				slog.ErrorContext(ctx, "push device key not sealed again", "device", at.id, "column", at.column, "error", err)
				return nil
			}
			if err != nil {
				return fmt.Errorf("%s %d: %w", at.table, at.id, err)
			}
			changes = append(changes, change{at, s.keys.Seal(at.purpose, plain)})
			return nil
		})
		if err != nil {
			return err
		}
		for _, c := range changes {
			// The table and column come from eachSealed, never from the input.
			query := "UPDATE " + c.at.table + " SET " + c.at.column + " = $1 WHERE id = $2" //nolint:gosec // G202: known names
			if _, err := tx.ExecContext(ctx, query, c.enc, c.at.id); err != nil {
				return fmt.Errorf("%s %d: %w", c.at.table, c.at.id, err)
			}
		}
		n = len(changes)
		return nil
	})
	return n, err
}

// sealed is where a ciphertext is, and the purpose it was sealed for.
type sealed struct {
	table, column string
	id            int64
	purpose       string
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// eachSealed calls fn with the VAPID key and the keys of every device.
func (s *Store) eachSealed(ctx context.Context, q querier, fn func(at sealed, enc []byte) error) error {
	type value struct {
		at  sealed
		enc []byte
	}
	var all []value
	add := func(at sealed, enc []byte) { all = append(all, value{at, enc}) }
	rows, err := q.QueryContext(ctx, "SELECT id, private_key_enc FROM push_vapid")
	if err != nil {
		return fmt.Errorf("read the VAPID key: %w", err)
	}
	for rows.Next() {
		var (
			id  int64
			enc []byte
		)
		if err := rows.Scan(&id, &enc); err != nil {
			_ = rows.Close()
			return err
		}
		add(sealed{"push_vapid", "private_key_enc", id, purposeVAPID}, enc)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	rows, err = q.QueryContext(ctx, "SELECT id, endpoint, p256dh_enc, auth_enc FROM push_subs ORDER BY id")
	if err != nil {
		return fmt.Errorf("read the devices: %w", err)
	}
	for rows.Next() {
		var (
			id        int64
			endpoint  string
			pub, auth []byte
		)
		if err := rows.Scan(&id, &endpoint, &pub, &auth); err != nil {
			_ = rows.Close()
			return err
		}
		add(sealed{"push_subs", "p256dh_enc", id, devicePurpose(purposeP256DH, endpoint)}, pub)
		add(sealed{"push_subs", "auth_enc", id, devicePurpose(purposeAuth, endpoint)}, auth)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, x := range all {
		if err := fn(x.at, x.enc); err != nil {
			return err
		}
	}
	return nil
}

// cleanLang keeps a language tag of letters, digits and hyphens.
func cleanLang(lang string) string {
	if len(lang) > maxLang || !onlyOf(lang, "-") {
		return ""
	}
	return lang
}

// onlyOf tells whether s holds only ASCII letters, digits and the runes of
// extra.
func onlyOf(s, extra string) bool {
	for _, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alnum && !strings.ContainsRune(extra, r) {
			return false
		}
	}
	return true
}

// truncate cuts s to at most n bytes, on a rune boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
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
