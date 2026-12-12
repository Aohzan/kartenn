package notify

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/webpush"
	"github.com/Aohzan/kartenn/internal/webpush/webpushtest"
)

type fixture struct {
	t        *testing.T
	db       *sql.DB
	keyBytes []byte
	keys     *secret.Keyring
	store    *Store
	// sessions are the session hashes of the users.
	sessions map[int64][]byte
	mu       sync.Mutex
	now      time.Time
}

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, secret.KeySize)
	_, _ = rand.Read(k)
	return k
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
	f := &fixture{t: t, db: database, sessions: map[int64][]byte{}, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)}
	f.keyBytes = newKey(t)
	if f.keys, err = secret.NewKeyring(f.keyBytes); err != nil {
		t.Fatal(err)
	}
	f.store = NewStore(database, f.keys, f.clock)
	return f
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) setNow(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
}

// user creates a user with a session, and returns their id.
func (f *fixture) user(name string) int64 {
	f.t.Helper()
	var id int64
	if err := f.db.QueryRowContext(f.t.Context(),
		"INSERT INTO users (name, email, oidc_issuer, oidc_sub) VALUES ($1, $2, $3, $4) RETURNING id",
		name, strings.ToLower(name)+"@example.org", "https://auth.example.org", name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	f.sessions[id] = f.session(id)
	return id
}

// session opens a session of the user for 30 days, and returns its hash.
func (f *fixture) session(userID int64) []byte {
	f.t.Helper()
	hash := make([]byte, 32)
	_, _ = rand.Read(hash)
	if _, err := f.db.ExecContext(f.t.Context(),
		"INSERT INTO sessions (id_hash, user_id, expires_at, created_at) VALUES ($1, $2, $3, $4)",
		hash, userID, f.clock().Add(30*24*time.Hour), f.clock()); err != nil {
		f.t.Fatal(err)
	}
	return hash
}

// newSub returns a subscription of a new browser at endpoint.
func newSub(t *testing.T, endpoint string) webpush.Subscription {
	t.Helper()
	b := webpushtest.NewBrowser()
	return webpush.Subscription{Endpoint: endpoint, P256DH: b.P256DH(), Auth: b.Auth}
}

// serviceSub returns a subscription of a new browser of the push service at
// path.
func serviceSub(svc *webpushtest.Service, path string) webpush.Subscription {
	endpoint, b := svc.Subscribe(path)
	return webpush.Subscription{Endpoint: endpoint, P256DH: b.P256DH(), Auth: b.Auth}
}

func (f *fixture) subscribe(userID int64, sub webpush.Subscription) int64 {
	f.t.Helper()
	id, err := f.store.Subscribe(f.t.Context(), userID, f.sessions[userID], sub, "fr-FR", "Firefox")
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func TestVAPIDIsCreatedOnce(t *testing.T) {
	f := newFixture(t)
	first, err := f.store.VAPID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Another instance on the same database, starting together.
	var wg sync.WaitGroup
	keys := make([]*webpush.Key, 4)
	for i := range keys {
		wg.Go(func() {
			k, err := NewStore(f.db, f.keys, nil).VAPID(t.Context())
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = k
		})
	}
	wg.Wait()
	for _, k := range keys {
		if k != nil && k.PublicKey() != first.PublicKey() {
			t.Error("another VAPID key was created")
		}
	}
	var enc []byte
	if err := f.db.QueryRowContext(t.Context(), "SELECT private_key_enc FROM push_vapid").Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(enc, first.Bytes()) {
		t.Error("the private key is stored in clear")
	}
	if _, err := NewStore(f.db, nil, nil).VAPID(t.Context()); !errors.Is(err, ErrNoKey) {
		t.Errorf("without a key: err = %v, want ErrNoKey", err)
	}
}

func TestSubscribe(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob := f.user("Alice"), f.user("Bob")
	sub := newSub(t, "https://push.example.org/a")
	id := f.subscribe(alice, sub)

	d, err := f.store.Device(ctx, alice, sub.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != id || d.UserID != alice || d.Lang != "fr-FR" || !bytes.Equal(d.Sub.P256DH, sub.P256DH) || !bytes.Equal(d.Sub.Auth, sub.Auth) {
		t.Errorf("device = %+v", d)
	}
	var pub, auth []byte
	if err := f.db.QueryRowContext(ctx, "SELECT p256dh_enc, auth_enc FROM push_subs WHERE id = $1", id).Scan(&pub, &auth); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(pub, sub.P256DH) || bytes.Contains(auth, sub.Auth) {
		t.Error("the keys of the device are stored in clear")
	}

	// The browser refreshes its keys: the same device.
	sub2 := newSub(t, sub.Endpoint)
	if again := f.subscribe(alice, sub2); again != id {
		t.Errorf("id = %d, want %d", again, id)
	}
	d, _ = f.store.Device(ctx, alice, sub.Endpoint)
	if !bytes.Equal(d.Sub.Auth, sub2.Auth) {
		t.Error("the keys were not refreshed")
	}

	// Bob logs in on the same browser and subscribes: the device is his.
	f.subscribe(bob, sub2)
	if _, err := f.store.Device(ctx, alice, sub.Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("Alice's device: err = %v, want ErrNotFound", err)
	}
	if ds, _ := f.store.Devices(ctx, bob); len(ds) != 1 {
		t.Errorf("Bob has %d devices, want 1", len(ds))
	}

	bad := sub
	bad.Endpoint = "http://push.example.org/a"
	if _, err := f.store.Subscribe(ctx, alice, f.sessions[alice], bad, "", ""); !errors.Is(err, webpush.ErrInvalid) {
		t.Errorf("http endpoint: err = %v", err)
	}
	bad = sub
	bad.Auth = []byte("short")
	if _, err := f.store.Subscribe(ctx, alice, f.sessions[alice], bad, "", ""); !errors.Is(err, webpush.ErrInvalid) {
		t.Errorf("short auth: err = %v", err)
	}
	if _, err := NewStore(f.db, nil, nil).Subscribe(ctx, alice, f.sessions[alice], sub, "", ""); !errors.Is(err, ErrNoKey) {
		t.Errorf("without a key: err = %v", err)
	}
}

func TestSubscribeKeepsMaxDevices(t *testing.T) {
	f := newFixture(t)
	alice := f.user("Alice")
	for i := range MaxDevices + 2 {
		f.setNow(f.clock().Add(time.Minute))
		f.subscribe(alice, newSub(t, fmt.Sprintf("https://push.example.org/%d", i)))
	}
	devices, err := f.store.Devices(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != MaxDevices {
		t.Fatalf("%d devices, want %d", len(devices), MaxDevices)
	}
	if devices[0].Sub.Endpoint != "https://push.example.org/2" {
		t.Errorf("oldest device kept: %s", devices[0].Sub.Endpoint)
	}
}

func TestSubscribeCleansTheDescription(t *testing.T) {
	f := newFixture(t)
	alice := f.user("Alice")
	sub := newSub(t, "https://push.example.org/a")
	if _, err := f.store.Subscribe(t.Context(), alice, f.sessions[alice], sub, `fr"><script>`, strings.Repeat("é", 300)); err != nil {
		t.Fatal(err)
	}
	var lang, ua string
	if err := f.db.QueryRowContext(t.Context(), "SELECT lang, user_agent FROM push_subs").Scan(&lang, &ua); err != nil {
		t.Fatal(err)
	}
	if lang != "" || len(ua) > maxUserAgent || !strings.HasPrefix(ua, "éé") || strings.ContainsRune(ua, '�') {
		t.Errorf("lang %q, user agent of %d bytes", lang, len(ua))
	}
}

// TestUnsubscribeOnlyOwnDevices checks that a user cannot delete another
// user's device.
func TestUnsubscribeOnlyOwnDevices(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob := f.user("Alice"), f.user("Bob")
	sub := newSub(t, "https://push.example.org/a")
	id := f.subscribe(alice, sub)
	if _, err := f.store.Unsubscribe(ctx, bob, sub.Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("Bob: err = %v, want ErrNotFound", err)
	}
	if _, err := f.store.Device(ctx, alice, sub.Endpoint); err != nil {
		t.Errorf("Alice's device is gone: %v", err)
	}
	if got, err := f.store.Unsubscribe(ctx, alice, sub.Endpoint); err != nil || got != id {
		t.Errorf("Alice: %d, %v", got, err)
	}
	if _, err := f.store.Unsubscribe(ctx, alice, sub.Endpoint); !errors.Is(err, ErrNotFound) {
		t.Errorf("again: err = %v, want ErrNotFound", err)
	}
}

func TestDevicesGoWithTheirUser(t *testing.T) {
	f := newFixture(t)
	alice := f.user("Alice")
	f.subscribe(alice, newSub(t, "https://push.example.org/a"))
	if _, err := f.db.ExecContext(t.Context(), "DELETE FROM users WHERE id = $1", alice); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM push_subs").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d devices left (%v)", n, err)
	}
}

func (f *fixture) push(svc *webpushtest.Service) *Push {
	f.t.Helper()
	base, _ := url.Parse("https://kartenn.example.org")
	push, err := NewPush(f.t.Context(), f.store, PushOptions{BaseURL: base, HTTP: svc.Client(), Now: f.clock})
	if err != nil {
		f.t.Fatal(err)
	}
	return push
}

func TestSendForgetsGoneDevices(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	svc := webpushtest.NewService(t)
	push := f.push(svc)
	alice := f.user("Alice")
	for _, path := range []string{"/ok", "/gone", "/unknown", "/busy"} {
		f.subscribe(alice, serviceSub(svc, path))
	}
	svc.SetStatus("/gone", http.StatusGone)
	svc.SetStatus("/unknown", http.StatusNotFound)
	svc.SetStatus("/busy", http.StatusTooManyRequests)

	devices, err := f.store.Devices(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	n := Notification{Title: "Kartenn", Body: "Test", URL: "/settings", Tag: "test"}
	errs := map[string]error{}
	for _, d := range devices {
		errs[strings.TrimPrefix(d.Sub.Endpoint, svc.URL())] = push.Send(ctx, d, n)
	}
	if errs["/ok"] != nil || !errors.Is(errs["/gone"], webpush.ErrGone) || !errors.Is(errs["/unknown"], webpush.ErrGone) {
		t.Errorf("errors = %v", errs)
	}
	var se *webpush.StatusError
	if !errors.As(errs["/busy"], &se) || se.Code != http.StatusTooManyRequests {
		t.Errorf("busy: %v", errs["/busy"])
	}
	left, _ := f.store.Devices(ctx, alice)
	var paths []string
	for _, d := range left {
		paths = append(paths, strings.TrimPrefix(d.Sub.Endpoint, svc.URL()))
	}
	if strings.Join(paths, " ") != "/ok /busy" {
		t.Errorf("devices left: %v", paths)
	}
	m := svc.Messages()[0]
	for name, want := range map[string]string{"Topic": "test", "Urgency": "normal", "Ttl": "43200"} {
		if got := m.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	var got Notification
	if err := json.Unmarshal(m.Payload, &got); err != nil || got != n {
		t.Errorf("payload = %s (%v), want %+v", m.Payload, err, n)
	}
}

func TestTopic(t *testing.T) {
	for tag, want := range map[string]string{
		"card-12-7": "card-12-7", "": "", "a b": "", strings.Repeat("x", 33): "", "é": "",
	} {
		if got := topic(tag); got != want {
			t.Errorf("topic(%q) = %q, want %q", tag, got, want)
		}
	}
}

func TestNotificationJSON(t *testing.T) {
	b, err := json.Marshal(Notification{Title: "Fnac", Body: "Expires tomorrow", URL: "https://k.example.org/cards/1"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"title":"Fnac","body":"Expires tomorrow","url":"https://k.example.org/cards/1"}` {
		t.Errorf("JSON = %s", b)
	}
}

func TestRotateKey(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.user("Alice")
	key, err := f.store.VAPID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sub := newSub(t, "https://push.example.org/a")
	f.subscribe(alice, sub)
	if stale, err := f.store.CheckKeys(ctx); err != nil || stale != 0 {
		t.Fatalf("CheckKeys = %d, %v", stale, err)
	}

	// A new key: the old one is unknown without KARTENN_ENCRYPTION_OLD_KEYS.
	newOnly, err := secret.NewKeyring(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(f.db, newOnly, nil).CheckKeys(ctx); err == nil {
		t.Error("CheckKeys accepted keys sealed by an unknown key")
	}

	next := newKey(t)
	both, err := secret.NewKeyring(next, f.keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	during := NewStore(f.db, both, nil)
	if stale, err := during.CheckKeys(ctx); err != nil || stale != 3 {
		t.Errorf("CheckKeys = %d, %v, want 3 stale", stale, err)
	}
	if n, err := during.RotateKey(ctx); err != nil || n != 3 {
		t.Fatalf("RotateKey = %d, %v", n, err)
	}
	if n, err := during.RotateKey(ctx); err != nil || n != 0 {
		t.Errorf("RotateKey again = %d, %v", n, err)
	}

	after, err := secret.NewKeyring(next)
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(f.db, after, nil)
	if stale, err := s.CheckKeys(ctx); err != nil || stale != 0 {
		t.Errorf("CheckKeys after = %d, %v", stale, err)
	}
	if k, err := s.VAPID(ctx); err != nil || k.PublicKey() != key.PublicKey() {
		t.Errorf("VAPID after the rotation: %v", err)
	}
	if d, err := s.Device(ctx, alice, sub.Endpoint); err != nil || !bytes.Equal(d.Sub.Auth, sub.Auth) {
		t.Errorf("device after the rotation: %v", err)
	}
}

// TestKeysOpenInTheirRowOnly checks that the keys of a device copied to
// another row do not open.
func TestKeysOpenInTheirRowOnly(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.user("Alice")
	f.subscribe(alice, newSub(t, "https://push.example.org/a"))
	f.subscribe(alice, newSub(t, "https://push.example.org/b"))
	if _, err := f.db.ExecContext(ctx, `UPDATE push_subs SET auth_enc = (SELECT auth_enc FROM push_subs WHERE endpoint = $1)
WHERE endpoint = $2`, "https://push.example.org/a", "https://push.example.org/b"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Device(ctx, alice, "https://push.example.org/b"); !errors.Is(err, secret.ErrCorrupt) {
		t.Errorf("err = %v, want ErrCorrupt", err)
	}
	// The run of the reminders skips it.
	ds, err := f.store.Devices(ctx, alice)
	if err != nil || len(ds) != 1 || ds[0].Sub.Endpoint != "https://push.example.org/a" {
		t.Errorf("Devices = %v, %v, want the device a only", ds, err)
	}
	// rotate-key leaves it as it is.
	next := newKey(t)
	both, err := secret.NewKeyring(next, f.keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := NewStore(f.db, both, nil).RotateKey(ctx); err != nil || n != 3 {
		t.Errorf("RotateKey = %d, %v, want the 2 keys of a and the readable one of b", n, err)
	}
}

// TestDevicesFollowTheirSession checks that only the devices of a lasting
// session of a user not disabled receive notifications, and that ending
// the session deletes its devices.
func TestDevicesFollowTheirSession(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	f.subscribe(alice, newSub(t, "https://push.example.org/a"))
	f.subscribe(bob, newSub(t, "https://push.example.org/b"))
	f.subscribe(carol, newSub(t, "https://push.example.org/c"))
	count := func(userID int64) int {
		ds, err := f.store.Devices(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		return len(ds)
	}
	// Alice logs out.
	if _, err := f.db.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = $1", f.sessions[alice]); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM push_subs WHERE user_id = $1", alice).Scan(&n); err != nil || n != 0 {
		t.Errorf("Alice has %d devices after her logout (%v)", n, err)
	}
	// Bob's session expires.
	if _, err := f.db.ExecContext(ctx, "UPDATE sessions SET expires_at = $1 WHERE id_hash = $2", f.clock(), f.sessions[bob]); err != nil {
		t.Fatal(err)
	}
	if count(bob) != 0 {
		t.Error("the device of an expired session receives notifications")
	}
	// Carol is disabled.
	if count(carol) != 1 {
		t.Fatal("Carol has no device")
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE users SET disabled_at = $1 WHERE id = $2", f.clock(), carol); err != nil {
		t.Fatal(err)
	}
	if count(carol) != 0 {
		t.Error("the device of a disabled user receives notifications")
	}
	// Bob logs in again: the device follows his new session.
	f.sessions[bob] = f.session(bob)
	f.subscribe(bob, newSub(t, "https://push.example.org/b"))
	if count(bob) != 1 {
		t.Error("the device did not follow the new session")
	}
}

// TestSendRecordsFailures checks that a device failing for FailingFor is
// deleted, and that a success resets its failures.
func TestSendRecordsFailures(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	svc := webpushtest.NewService(t)
	push := f.push(svc)
	alice := f.user("Alice")
	f.subscribe(alice, serviceSub(svc, "/a"))
	state := func() (failures int, since, success sql.NullTime) {
		if err := f.db.QueryRowContext(ctx, "SELECT failures, failing_since, last_success_at FROM push_subs").Scan(&failures, &since, &success); err != nil {
			t.Fatal(err)
		}
		return
	}
	send := func() error {
		ds, err := f.store.Devices(ctx, alice)
		if err != nil || len(ds) != 1 {
			t.Fatalf("devices %v, %v", ds, err)
		}
		return push.Send(ctx, ds[0], Notification{Title: "Kartenn", URL: "/settings"})
	}

	svc.SetStatus("/a", http.StatusServiceUnavailable)
	start := f.clock()
	for range 3 {
		if err := send(); err == nil || errors.Is(err, webpush.ErrGone) {
			t.Fatalf("err = %v, want a failure", err)
		}
		f.setNow(f.clock().Add(time.Hour))
	}
	if n, since, _ := state(); n != 3 || !since.Time.Equal(start) {
		t.Errorf("failures %d since %v, want 3 since %v", n, since.Time, start)
	}
	svc.SetStatus("/a", http.StatusCreated)
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if n, since, success := state(); n != 0 || since.Valid || !success.Time.Equal(f.clock()) {
		t.Errorf("after a success: failures %d, since %v, last success %v", n, since, success)
	}

	svc.SetStatus("/a", http.StatusInternalServerError)
	if err := send(); err == nil {
		t.Fatal("no failure")
	}
	f.setNow(f.clock().Add(FailingFor - time.Minute))
	if err := send(); errors.Is(err, webpush.ErrGone) {
		t.Fatal("deleted before FailingFor")
	}
	f.setNow(f.clock().Add(time.Minute))
	if err := send(); !errors.Is(err, webpush.ErrGone) {
		t.Fatalf("after FailingFor: err = %v, want ErrGone", err)
	}
	if ds, _ := f.store.Devices(ctx, alice); len(ds) != 0 {
		t.Error("the failing device was not deleted")
	}
}
