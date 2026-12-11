package auth

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/db"
)

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newStore(t *testing.T) (*Store, *sql.DB, *clock) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 1, 9, 30, 15, 123456789, time.UTC)}
	return NewStore(database, c.Now), database, c
}

var alice = Identity{Issuer: "https://auth.example.org", Subject: "a1", Email: "alice@example.org", Name: "Alice"}

func TestUpsertUserCreatesThenUpdates(t *testing.T) {
	s, database, _ := newStore(t)
	ctx := t.Context()
	first, err := s.UpsertUser(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "Alice" || first.Email != "alice@example.org" || first.Locale != "" {
		t.Errorf("created %+v", first)
	}

	renamed := alice
	renamed.Name, renamed.Email = "Alice B.", ""
	second, err := s.UpsertUser(ctx, renamed)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.Name != "Alice B." || second.Email != "" {
		t.Errorf("updated %+v, want the same user %d renamed, without email", second, first.ID)
	}

	other := alice
	other.Issuer = "https://other.example.org" // same sub, other provider
	third, err := s.UpsertUser(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if third.ID == first.ID {
		t.Error("the same sub at another issuer must be another user")
	}

	var n int
	if err := database.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil || n != 2 {
		t.Errorf("users = %d (%v), want 2", n, err)
	}
}

func TestUpsertUserRefusesADisabledUser(t *testing.T) {
	s, database, c := newStore(t)
	ctx := t.Context()
	u, err := s.UpsertUser(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateSession(ctx, u.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, "UPDATE users SET disabled_at = $1 WHERE id = $2", c.Now(), u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUser(ctx, alice); !errors.Is(err, ErrDisabled) {
		t.Errorf("login of a disabled user: err = %v, want ErrDisabled", err)
	}
	if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("session of a disabled user: err = %v, want ErrNoSession", err)
	}
}

func TestSessionLifecycle(t *testing.T) {
	s, database, c := newStore(t)
	ctx := t.Context()
	u, err := s.UpsertUser(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateSession(ctx, u.ID, strings.Repeat("é", 200))
	if err != nil {
		t.Fatal(err)
	}

	// Only the hash of the token is stored.
	var hash []byte
	var ua string
	if err := database.QueryRowContext(ctx, "SELECT id_hash, user_agent FROM sessions").Scan(&hash, &ua); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(hash, []byte(token)) || !bytes.Equal(hash, hashToken(token)) {
		t.Error("the session must be stored as the SHA-256 of its token")
	}
	if len(ua) > maxUserAgent || !strings.HasPrefix(ua, "éé") || strings.ContainsRune(ua, '�') {
		t.Errorf("user agent kept as %d bytes %q", len(ua), ua)
	}

	sess, err := s.Authenticate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if sess.User != u || sess.Renewed || !sess.Expires.Equal(expiry(c.Now())) {
		t.Errorf("session = %+v, want user %+v expiring at %v", sess, u, expiry(c.Now()))
	}
	for _, bad := range []string{"", "nope", token + "x"} {
		if _, err := s.Authenticate(ctx, bad); !errors.Is(err, ErrNoSession) {
			t.Errorf("token %q: err = %v, want ErrNoSession", bad, err)
		}
	}

	// Less than a day later: no renewal, no write.
	c.Add(renewEvery - time.Minute)
	if sess, err = s.Authenticate(ctx, token); err != nil || sess.Renewed {
		t.Fatalf("after 23h59: %+v, %v; want no renewal", sess, err)
	}
	// A day later: renewed to SessionTTL from now.
	c.Add(2 * time.Minute)
	if sess, err = s.Authenticate(ctx, token); err != nil || !sess.Renewed || !sess.Expires.Equal(expiry(c.Now())) {
		t.Fatalf("after a day: %+v, %v; want a renewal to %v", sess, err, expiry(c.Now()))
	}
	// So it outlives its first expiry...
	c.Add(SessionTTL - time.Hour)
	if _, err = s.Authenticate(ctx, token); err != nil {
		t.Fatalf("renewed session: %v", err)
	}
	// ...but not SessionTTL without use.
	c.Add(SessionTTL)
	if _, err = s.Authenticate(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session: err = %v, want ErrNoSession", err)
	}

	// The next login removes the expired session.
	if _, err := s.CreateSession(ctx, u.ID, ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := database.QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions = %d (%v), want only the new one", n, err)
	}
}

func TestDeleteSession(t *testing.T) {
	s, _, _ := newStore(t)
	ctx := t.Context()
	u, err := s.UpsertUser(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateSession(ctx, u.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("deleted session: err = %v, want ErrNoSession", err)
	}
	if err := s.DeleteSession(ctx, "unknown"); err != nil {
		t.Errorf("unknown token: %v", err)
	}
}
