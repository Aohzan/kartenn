package apikey

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/db"
)

type fixture struct {
	t     *testing.T
	db    *sql.DB
	store *Store
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: database, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)}
	f.store = NewStore(database, func() time.Time { return f.now })
	return f
}

func (f *fixture) user(name string) int64 {
	f.t.Helper()
	var id int64
	if err := f.db.QueryRowContext(f.t.Context(),
		"INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ($1, $2, $3) RETURNING id",
		name, "https://auth.example.org", name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) create(userID int64, name string, canWrite bool) (Key, string) {
	f.t.Helper()
	k, raw, err := f.store.Create(f.t.Context(), userID, name, canWrite)
	if err != nil {
		f.t.Fatal(err)
	}
	return k, raw
}

var keyFormat = regexp.MustCompile(`^ktn_[0-9a-f]{8}_[A-Z2-7]{26}$`)

func TestCreateStoresOnlyTheHash(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, raw := f.create(alice, "  Claude Code  ", false)
	if !keyFormat.MatchString(raw) {
		t.Fatalf("key %q does not match %s", raw, keyFormat)
	}
	if k.Name != "Claude Code" || k.CanWrite || !strings.HasPrefix(raw, "ktn_"+k.Prefix+"_") {
		t.Errorf("key = %+v", k)
	}
	secret := raw[len("ktn_"+k.Prefix+"_"):]
	var stored []byte
	if err := f.db.QueryRowContext(t.Context(), "SELECT secret_hash FROM api_keys WHERE id = $1", k.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(secret))
	if !bytes.Equal(stored, want[:]) {
		t.Error("the database does not hold the SHA-256 of the secret")
	}
	// Nothing in the row holds the secret.
	rows, err := f.db.QueryContext(t.Context(), "SELECT * FROM api_keys")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, _ := rows.Columns()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			if s, ok := v.(string); ok && strings.Contains(s, secret) {
				t.Errorf("column %s holds the secret", cols[i])
			}
			if b, ok := v.([]byte); ok && bytes.Contains(b, []byte(secret)) {
				t.Errorf("column %s holds the secret", cols[i])
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCreateChecksTheName(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	for _, name := range []string{"", "   ", strings.Repeat("a", MaxName+1), "a\nb", "a\u202eb"} {
		if _, _, err := f.store.Create(t.Context(), alice, name, false); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Create(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestCreateLimitsTheKeys(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	var last Key
	for range MaxKeys {
		last, _ = f.create(alice, "key", false)
	}
	if _, _, err := f.store.Create(t.Context(), alice, "one more", false); !errors.Is(err, ErrTooMany) {
		t.Fatalf("Create beyond MaxKeys = %v, want ErrTooMany", err)
	}
	if err := f.store.Revoke(t.Context(), alice, last.ID); err != nil {
		t.Fatal(err)
	}
	f.create(alice, "one more", false)
}

func TestAuthenticate(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, raw := f.create(alice, "assistant", true)
	got, err := f.store.Authenticate(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != k.ID || got.UserID != alice || !got.CanWrite || !got.LastUsedAt.Equal(f.now) {
		t.Errorf("Authenticate = %+v", got)
	}
	prefix := "ktn_" + k.Prefix + "_"
	other := []byte(raw[len(prefix):])
	other[0] ^= 1
	for _, bad := range []string{
		"", raw + "x", strings.TrimPrefix(raw, "ktn_"), "glad_" + raw[4:], strings.ToUpper(raw),
		prefix + string(other), "ktn_00000000_" + raw[len(prefix):],
	} {
		if _, err := f.store.Authenticate(t.Context(), bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Authenticate(%q) = %v, want ErrInvalidKey", bad, err)
		}
	}
}

func TestAuthenticateTouchesOnceAMinute(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	_, raw := f.create(alice, "assistant", false)
	first := f.now
	if _, err := f.store.Authenticate(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(30 * time.Second)
	if k, _ := f.store.Authenticate(t.Context(), raw); !k.LastUsedAt.Equal(first) {
		t.Errorf("last used at %v, want %v", k.LastUsedAt, first)
	}
	f.now = f.now.Add(time.Minute)
	if k, _ := f.store.Authenticate(t.Context(), raw); !k.LastUsedAt.Equal(f.now) {
		t.Errorf("last used at %v, want %v", k.LastUsedAt, f.now)
	}
	keys, err := f.store.List(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || !keys[0].LastUsedAt.Equal(f.now) {
		t.Errorf("List = %+v", keys)
	}
}

func TestRevokedKeyOrDisabledUserFails(t *testing.T) {
	f := newFixture(t)
	alice, bob := f.user("alice"), f.user("bob")
	k, raw := f.create(alice, "assistant", false)
	if err := f.store.Revoke(t.Context(), bob, k.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Revoke by another user = %v, want ErrNotFound", err)
	}
	if err := f.store.Revoke(t.Context(), alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Revoke(t.Context(), alice, k.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Revoke again = %v, want ErrNotFound", err)
	}
	if _, err := f.store.Authenticate(t.Context(), raw); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("revoked key: %v, want ErrInvalidKey", err)
	}
	if keys, _ := f.store.List(t.Context(), alice); len(keys) != 0 {
		t.Errorf("List shows a revoked key: %+v", keys)
	}

	_, raw = f.create(bob, "assistant", false)
	if _, err := f.db.ExecContext(t.Context(), "UPDATE users SET disabled_at = $1 WHERE id = $2", f.now, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Authenticate(t.Context(), raw); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("key of a disabled user: %v, want ErrInvalidKey", err)
	}
}

func TestLogAndCalls(t *testing.T) {
	f := newFixture(t)
	alice, bob := f.user("alice"), f.user("bob")
	k, raw := f.create(alice, "assistant", false)
	kb, _ := f.create(bob, "other", false)
	for _, c := range []Call{
		{KeyID: k.ID, Tool: "list_wallets", Outcome: OK},
		{KeyID: k.ID, Tool: "create_card", Outcome: Denied, Error: "read-only"},
		{KeyID: kb.ID, Tool: "list_brands", Outcome: OK},
	} {
		f.now = f.now.Add(time.Second)
		if err := f.store.Log(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	calls, err := f.store.Calls(t.Context(), alice, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].Tool != "create_card" || calls[0].Outcome != Denied || calls[0].KeyName != "assistant" ||
		calls[1].Tool != "list_wallets" {
		t.Errorf("Calls = %+v", calls)
	}

	// Old calls go when any key is used, those of revoked keys included.
	if err := f.store.Revoke(t.Context(), bob, kb.ID); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(LogRetention + time.Hour)
	if err := f.store.Log(t.Context(), Call{KeyID: k.ID, Tool: "get_card", Outcome: OK}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Authenticate(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if n := f.count("SELECT count(*) FROM api_call_log"); n != 1 {
		t.Errorf("%d calls, want the recent one only", n)
	}
	// At most once an hour.
	if err := f.store.Log(t.Context(), Call{KeyID: k.ID, Tool: "get_card", Outcome: OK}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(LogRetention)
	if _, err := f.store.Authenticate(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if n := f.count("SELECT count(*) FROM api_call_log"); n != 2 {
		t.Errorf("%d calls, want 2: pruned again within the hour", n)
	}
	f.now = f.now.Add(pruneEvery)
	if _, err := f.store.Authenticate(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if n := f.count("SELECT count(*) FROM api_call_log"); n != 0 {
		t.Errorf("%d calls, want 0", n)
	}
}

func (f *fixture) count(query string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.db.QueryRowContext(f.t.Context(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func TestLogOfAnUnknownCard(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, _ := f.create(alice, "assistant", false)
	if err := f.store.Log(t.Context(), Call{KeyID: k.ID, Tool: "get_card", CardID: 999, Outcome: Error, Error: "card not found"}); err != nil {
		t.Fatal(err)
	}
	calls, err := f.store.Calls(t.Context(), alice, 10)
	if err != nil || len(calls) != 1 || calls[0].CardID != 0 || calls[0].Outcome != Error {
		t.Errorf("Calls = %+v, %v", calls, err)
	}
}

func TestCreateDrawsAnotherPrefix(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	first, _ := f.create(alice, "first", false)
	// The first draw gives the prefix of the first key, taken.
	draws := []string{first.Prefix, "0badc0de"}
	f.store.prefix = func() string {
		p := draws[0]
		draws = draws[1:]
		return p
	}
	k, raw := f.create(alice, "retried", false)
	if k.Prefix != "0badc0de" {
		t.Errorf("prefix %q", k.Prefix)
	}
	if !strings.HasPrefix(raw, "ktn_"+k.Prefix+"_") {
		t.Errorf("key %+v", k)
	}
	if _, err := f.store.Lookup(t.Context(), raw); err != nil {
		t.Error(err)
	}
	// It gives up after createAttempts draws.
	f.store.prefix = func() string { return first.Prefix }
	if _, _, err := f.store.Create(t.Context(), alice, "unlucky", false); !isUnique(err) {
		t.Errorf("Create = %v", err)
	}
}
