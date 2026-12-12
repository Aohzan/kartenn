package web

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/webpush/webpushtest"
)

// subscription is the PushSubscription.toJSON() of a browser at endpoint,
// a new one when b is nil.
func subscription(endpoint string, b *webpushtest.Browser) map[string]any {
	if b == nil {
		b = webpushtest.NewBrowser()
	}
	enc := base64.RawURLEncoding
	return map[string]any{
		"endpoint":       endpoint,
		"expirationTime": nil,
		"keys":           map[string]string{"p256dh": enc.EncodeToString(b.P256DH()), "auth": enc.EncodeToString(b.Auth)},
		"lang":           "fr",
	}
}

// device subscribes a new browser of the push service at path, and returns
// its PushSubscription.toJSON().
func (a *app) device(path string) map[string]any {
	return subscription(a.push.Subscribe(path))
}

// postJSON posts a JSON body, as push.js does.
func (b *browser) postJSON(target string, body any) *httptest.ResponseRecorder {
	b.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		b.t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(b.t.Context(), http.MethodPost, target, strings.NewReader(string(data)))
	return b.send(req, http.Header{"Content-Type": {"application/json"}, "Sec-Fetch-Site": {"same-origin"}})
}

// devices counts the devices of the user named name.
func (a *app) devices(t *testing.T, name string) int {
	t.Helper()
	var n int
	if err := a.db.QueryRowContext(t.Context(), `SELECT count(*) FROM push_subs s JOIN users u ON u.id = s.user_id
WHERE u.name = $1`, name).Scan(&n); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	return n
}

func TestPushSubscription(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	sub := a.device("/push/alice")

	// Scripts get 401, not the login page.
	if rec := alice.postJSON("/push/subscriptions", sub); rec.Code != http.StatusUnauthorized {
		t.Errorf("logged out: %d, want 401", rec.Code)
	}
	alice.mustLogin()
	settings := alice.page("/settings")
	if !strings.Contains(settings, "data-push-setting data-key=\"") || !strings.Contains(settings, "Rappels d’expiration") {
		t.Errorf("the settings page lacks the notifications:\n%s", settings)
	}
	if rec := alice.postJSON("/push/subscriptions", sub); rec.Code != http.StatusNoContent {
		t.Fatalf("subscribe: %d %s", rec.Code, rec.Body)
	}
	if rec := alice.postJSON("/push/subscriptions", sub); rec.Code != http.StatusNoContent {
		t.Fatalf("subscribe again: %d %s", rec.Code, rec.Body)
	}
	if n := a.devices(t, "Alice"); n != 1 {
		t.Errorf("Alice has %d devices, want 1", n)
	}

	if rec := alice.postJSON("/push/test", map[string]string{"endpoint": sub["endpoint"].(string)}); rec.Code != http.StatusNoContent {
		t.Fatalf("test: %d %s", rec.Code, rec.Body)
	}
	msgs := a.push.Messages()
	if len(msgs) != 1 {
		t.Fatalf("the push service received %d messages, want 1", len(msgs))
	}
	if got := msgs[0]; got.Header.Get("Topic") != "test" || !strings.HasPrefix(got.Header.Get("Authorization"), "vapid t=") {
		t.Errorf("headers = %v", got.Header)
	}
	var n map[string]string
	if err := json.Unmarshal(msgs[0].Payload, &n); err != nil {
		t.Fatal(err)
	}
	if n["title"] != "Kartenn" || n["body"] != a.i18n.Locale("fr").T("push.test") || n["url"] != "/settings" || n["lang"] != "fr" {
		t.Errorf("payload = %v", n)
	}

	if rec := alice.postJSON("/push/subscriptions/delete", map[string]string{"endpoint": sub["endpoint"].(string)}); rec.Code != http.StatusNoContent {
		t.Fatalf("unsubscribe: %d %s", rec.Code, rec.Body)
	}
	if n := a.devices(t, "Alice"); n != 0 {
		t.Errorf("Alice has %d devices, want 0", n)
	}
}

// TestPushSubscriptionsOfOthers checks that a user cannot delete nor test
// another user's device.
func TestPushSubscriptionsOfOthers(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	sub := a.device("/push/alice")
	endpoint := sub["endpoint"].(string)
	if rec := alice.postJSON("/push/subscriptions", sub); rec.Code != http.StatusNoContent {
		t.Fatalf("subscribe: %d", rec.Code)
	}
	for _, path := range []string{"/push/subscriptions/delete", "/push/test"} {
		if rec := bob.postJSON(path, map[string]string{"endpoint": endpoint}); rec.Code != http.StatusNotFound {
			t.Errorf("Bob %s: %d, want 404", path, rec.Code)
		}
	}
	if n := a.devices(t, "Alice"); n != 1 {
		t.Errorf("Alice has %d devices, want 1", n)
	}
	if n := len(a.push.Messages()); n != 0 {
		t.Errorf("the push service received %d messages", n)
	}
}

func TestPushTestOfAGoneDevice(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	sub := a.device("/push/gone")
	endpoint := sub["endpoint"].(string)
	a.push.SetStatus("/push/gone", http.StatusGone)
	if rec := alice.postJSON("/push/subscriptions", sub); rec.Code != http.StatusNoContent {
		t.Fatalf("subscribe: %d", rec.Code)
	}
	if rec := alice.postJSON("/push/test", map[string]string{"endpoint": endpoint}); rec.Code != http.StatusGone {
		t.Errorf("test: %d, want 410", rec.Code)
	}
	if n := a.devices(t, "Alice"); n != 0 {
		t.Errorf("the gone device was kept")
	}
	a.push.SetStatus("/push/busy", http.StatusServiceUnavailable)
	sub = a.device("/push/busy")
	endpoint = sub["endpoint"].(string)
	alice.postJSON("/push/subscriptions", sub)
	if rec := alice.postJSON("/push/test", map[string]string{"endpoint": endpoint}); rec.Code != http.StatusBadGateway {
		t.Errorf("test of a busy push service: %d, want 502", rec.Code)
	}
}

func TestPushSubscriptionIsChecked(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	valid := a.device("/push/a")

	httpEndpoint := subscription("http://push.example.org/a", nil)
	badKeys := a.device("/push/a")
	badKeys["keys"] = map[string]string{"p256dh": "AAAA", "auth": "AAAA"}
	for name, body := range map[string]any{
		"http endpoint": httpEndpoint, "bad keys": badKeys, "no endpoint": map[string]string{}, "not an object": "x",
	} {
		if rec := alice.postJSON("/push/subscriptions", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, rec.Code)
		}
	}
	data, _ := json.Marshal(valid)
	for name, header := range map[string]http.Header{
		"form":       {"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"same-origin"}},
		"cross-site": {"Content-Type": {"application/json"}, "Sec-Fetch-Site": {"cross-site"}},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/push/subscriptions", strings.NewReader(string(data)))
		rec := alice.send(req, header)
		if want := map[string]int{"form": http.StatusUnsupportedMediaType, "cross-site": http.StatusForbidden}[name]; rec.Code != want {
			t.Errorf("%s: %d, want %d", name, rec.Code, want)
		}
	}
	big := a.device("/push/" + strings.Repeat("x", 9000))
	if rec := alice.postJSON("/push/subscriptions", big); rec.Code != http.StatusBadRequest {
		t.Errorf("large body: %d, want 400", rec.Code)
	}
	if n := a.devices(t, "Alice"); n != 0 {
		t.Errorf("Alice has %d devices, want 0", n)
	}
}

func TestPushWithoutKey(t *testing.T) {
	a := newApp(t, appOptions{noKey: true})
	alice := a.browser(t)
	alice.mustLogin()
	settings := alice.page("/settings")
	if strings.Contains(settings, "data-push-setting") || !strings.Contains(settings, "Indisponibles") {
		t.Errorf("the settings page offers notifications without a key:\n%s", settings)
	}
	if rec := alice.postJSON("/push/subscriptions", subscription("https://push.example.org/a", nil)); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("subscribe: %d, want 503", rec.Code)
	}
}

// TestPushTestsAreLimited checks that a user sends at most
// pushTestsPerHour test notifications an hour.
func TestPushTestsAreLimited(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	endpoint := func(b *browser, path string) map[string]string {
		sub := a.device(path)
		if rec := b.postJSON("/push/subscriptions", sub); rec.Code != http.StatusNoContent {
			t.Fatalf("subscribe: %d", rec.Code)
		}
		return map[string]string{"endpoint": sub["endpoint"].(string)}
	}
	mine, bobs := endpoint(alice, "/push/alice"), endpoint(bob, "/push/bob")
	for i := range pushTestsPerHour {
		if rec := alice.postJSON("/push/test", mine); rec.Code != http.StatusNoContent {
			t.Fatalf("test %d: %d", i, rec.Code)
		}
		a.clock.Add(time.Minute)
	}
	rec := alice.postJSON("/push/test", mine)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("one test too many: %d, want 429 with Retry-After", rec.Code)
	}
	// Bob has his own limit.
	if rec := bob.postJSON("/push/test", bobs); rec.Code != http.StatusNoContent {
		t.Errorf("Bob: %d", rec.Code)
	}
	a.clock.Add(time.Hour - pushTestsPerHour*time.Minute)
	if rec := alice.postJSON("/push/test", mine); rec.Code != http.StatusNoContent {
		t.Errorf("an hour after the first test: %d", rec.Code)
	}
	if n := len(a.push.Messages()); n != pushTestsPerHour+2 {
		t.Errorf("%d messages, want %d", n, pushTestsPerHour+2)
	}
}

// TestLogoutDeletesTheDevices checks that a logout, even without
// JavaScript, deletes the devices of the session only.
func TestLogoutDeletesTheDevices(t *testing.T) {
	a := newApp(t, appOptions{})
	phone, laptop := a.browser(t), a.browser(t)
	phone.mustLogin()
	laptop.mustLogin()
	for b, path := range map[*browser]string{phone: "/push/phone", laptop: "/push/laptop"} {
		if rec := b.postJSON("/push/subscriptions", a.device(path)); rec.Code != http.StatusNoContent {
			t.Fatalf("subscribe: %d", rec.Code)
		}
	}
	if n := a.devices(t, "Alice"); n != 2 {
		t.Fatalf("Alice has %d devices, want 2", n)
	}
	phone.do(http.MethodPost, "/auth/logout", http.Header{"Sec-Fetch-Site": {"same-origin"}})
	if n := a.devices(t, "Alice"); n != 1 {
		t.Errorf("Alice has %d devices after logging out on one, want 1", n)
	}
}

func TestServiceWorkerHasTheVAPIDKey(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	sw := b.page("/sw.js")
	b.mustLogin()
	settings := b.page("/settings")
	start := strings.Index(settings, `data-key="`) + len(`data-key="`)
	key := settings[start : start+strings.Index(settings[start:], `"`)]
	if len(key) < 80 || !strings.Contains(sw, "const VAPID_KEY = \""+key+"\";") {
		t.Errorf("sw.js lacks the VAPID key %q", key)
	}
	if !strings.Contains(newApp(t, appOptions{noKey: true}).browser(t).page("/sw.js"), `const VAPID_KEY = "";`) {
		t.Error("sw.js without a key has a VAPID key")
	}
}

func TestReminderSettings(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	settings := alice.page("/settings")
	for _, days := range []string{"30", "7", "1"} {
		if !strings.Contains(settings, `name="d`+days+`" value="off" aria-pressed="true">J-`+days+`</button>`) {
			t.Errorf("J-%s is not on:\n%s", days, settings)
		}
	}
	mustSee(t, alice.post("/settings/reminders", url.Values{"d7": {"off"}}), "/settings#reminders")
	mustSee(t, alice.post("/settings/reminders", url.Values{"d1": {"off"}, "d3": {"off"}, "d30": {"maybe"}}), "/settings#reminders")
	settings = alice.page("/settings")
	for days, on := range map[string]bool{"30": true, "7": false, "1": false} {
		want := `name="d` + days + `" value="off" aria-pressed="true"`
		if !on {
			want = `name="d` + days + `" value="on" aria-pressed="false"`
		}
		if !strings.Contains(settings, want) {
			t.Errorf("J-%s: want %s", days, want)
		}
	}
	mustSee(t, alice.post("/settings/reminders", url.Values{"d7": {"on"}}), "/settings#reminders")
	if !strings.Contains(alice.page("/settings"), `name="d7" value="off" aria-pressed="true"`) {
		t.Error("J-7 is not on again")
	}

	// Each user has their own settings.
	bob := a.loginAs(t, "Bob")
	if !strings.Contains(bob.page("/settings"), `name="d1" value="off" aria-pressed="true"`) {
		t.Error("Bob's J-1 is off")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/settings/reminders", strings.NewReader("d30=off"))
	rec := bob.send(req, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"cross-site"}})
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d, want 403", rec.Code)
	}
}

func TestReminderSettingsWithoutKey(t *testing.T) {
	a := newApp(t, appOptions{noKey: true})
	alice := a.browser(t)
	alice.mustLogin()
	if strings.Contains(alice.page("/settings"), "/settings/reminders") {
		t.Error("the reminder settings are shown without a key")
	}
	if rec := alice.post("/settings/reminders", url.Values{"d7": {"off"}}); rec.Code != http.StatusNotFound {
		t.Errorf("POST: %d, want 404", rec.Code)
	}
}
