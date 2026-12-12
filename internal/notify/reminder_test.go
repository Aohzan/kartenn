package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/wallet"
	"github.com/Aohzan/kartenn/internal/webpush/webpushtest"
)

var paris = mustLoad("Europe/Paris")

func mustLoad(name string) *time.Location {
	tz, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return tz
}

func TestNextRun(t *testing.T) {
	utc := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tt := range []struct {
		name, tz, now, want string
	}{
		{"before 09:00", "Europe/Paris", "2026-12-01T07:59:00Z", "2026-12-01T08:00:00Z"},
		{"at 09:00", "Europe/Paris", "2026-12-01T08:00:00Z", "2026-12-02T08:00:00Z"},
		{"evening", "Europe/Paris", "2026-12-01T22:30:00Z", "2026-12-02T08:00:00Z"},
		{"after midnight in Paris, the day before in UTC", "Europe/Paris", "2026-12-01T23:30:00Z", "2026-12-02T08:00:00Z"},
		{"night before summer time (23 hours)", "Europe/Paris", "2027-03-27T09:00:00Z", "2027-03-28T07:00:00Z"},
		{"night before winter time (25 hours)", "Europe/Paris", "2026-10-24T08:00:00Z", "2026-10-25T08:00:00Z"},
		{"daylight saving time in New York", "America/New_York", "2027-03-13T15:00:00Z", "2027-03-14T13:00:00Z"},
		{"half hour zone", "Asia/Kolkata", "2026-12-01T03:00:00Z", "2026-12-01T03:30:00Z"},
		{"ahead of UTC by 14 hours", "Pacific/Kiritimati", "2026-12-01T18:00:00Z", "2026-12-01T19:00:00Z"},
		{"UTC", "UTC", "2026-12-01T09:00:00Z", "2026-12-02T09:00:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tz := mustLoad(tt.tz)
			got := nextRun(utc(tt.now), tz)
			if !got.Equal(utc(tt.want)) {
				t.Errorf("nextRun = %s, want %s", got.UTC().Format(time.RFC3339), tt.want)
			}
			if got.In(tz).Hour() != RunHour || got.In(tz).Minute() != 0 {
				t.Errorf("nextRun at %s local time", got.In(tz).Format("15:04"))
			}
		})
	}
}

func TestDaysLeft(t *testing.T) {
	date := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, tt := range []struct {
		name    string
		now     time.Time
		tz      string
		expires time.Time
		want    int
	}{
		{"Paris is already tomorrow", time.Date(2026, 12, 7, 23, 30, 0, 0, time.UTC), "Europe/Paris", date(2026, 12, 9), 1},
		{"UTC is still today", time.Date(2026, 12, 7, 23, 30, 0, 0, time.UTC), "UTC", date(2026, 12, 9), 2},
		{"Los Angeles is still yesterday", time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC), "America/Los_Angeles", date(2026, 12, 9), 2},
		{"the last valid day", time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC), "Europe/Paris", date(2026, 12, 9), 0},
		{"expired", time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC), "Europe/Paris", date(2026, 12, 9), -1},
		{"across the change to summer time", time.Date(2027, 3, 27, 8, 0, 0, 0, time.UTC), "Europe/Paris", date(2027, 4, 3), 7},
		{"across the change to winter time", time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC), "Europe/Paris", date(2026, 11, 23), 30},
	} {
		if got := daysLeft(today(tt.now, mustLoad(tt.tz)), tt.expires); got != tt.want {
			t.Errorf("%s: %d days, want %d", tt.name, got, tt.want)
		}
	}
}

func TestThreshold(t *testing.T) {
	all := defaultPrefs()
	only30 := Prefs{30: true}
	none := Prefs{}
	for _, tt := range []struct {
		prefs Prefs
		days  int
		want  int
	}{
		{all, 31, 0}, {all, 30, 30}, {all, 29, 30}, {all, 10, 30}, {all, 7, 7}, {all, 5, 7},
		{all, 4, 7}, {all, 1, 1}, {all, 0, 1}, {all, -1, 0},
		// J-7 is at most catchUpDays away: J-30 is skipped.
		{all, 9, 0}, {all, 8, 0},
		// J-1 is at most catchUpDays away: J-7 is skipped.
		{all, 3, 0}, {all, 2, 0},
		{only30, 5, 30}, {only30, 0, 30}, {none, 1, 0},
		{Prefs{30: true, 7: false, 1: true}, 6, 30},
		{Prefs{30: true, 7: false, 1: true}, 3, 0},
		{Prefs{30: false, 7: true, 1: false}, 2, 7},
	} {
		got, ok := tt.prefs.threshold(tt.days)
		if got != tt.want || ok != (tt.want != 0) {
			t.Errorf("threshold(%v, %d) = %d, %v, want %d", tt.prefs, tt.days, got, ok, tt.want)
		}
	}
}

func TestPrefs(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.user("Alice")
	p, err := f.store.Prefs(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if !p[30] || !p[7] || !p[1] {
		t.Errorf("default prefs = %v, want all on", p)
	}
	if err := f.store.SetPref(ctx, alice, 7, false); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetPref(ctx, alice, 1, false); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetPref(ctx, alice, 1, true); err != nil {
		t.Fatal(err)
	}
	if p, _ = f.store.Prefs(ctx, alice); !p[30] || p[7] || !p[1] {
		t.Errorf("prefs = %v, want J-7 off", p)
	}
	if err := f.store.SetPref(ctx, alice, 3, false); err == nil {
		t.Error("a threshold of 3 days was set")
	}
}

// world is a fixture with wallets, cards, a push service and reminders.
type world struct {
	*fixture
	svc       *webpushtest.Service
	push      *Push
	reminders *Reminders
	cards     *card.Store
	wallets   *wallet.Store
}

func newWorld(t *testing.T) *world {
	t.Helper()
	f := newFixture(t)
	// 10:30 in Paris.
	f.setNow(time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC))
	w := &world{fixture: f, svc: webpushtest.NewService(t)}
	w.push = f.push(w.svc)
	bundle, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	w.reminders = w.instance(bundle)
	w.cards = card.NewStore(f.db, f.keys, f.clock)
	w.wallets = wallet.NewStore(f.db, f.clock)
	return w
}

// instance returns the reminders of another instance on the database.
func (w *world) instance(bundle *i18n.Bundle) *Reminders {
	return NewReminders(w.push, RemindersOptions{I18n: bundle, TimeZone: paris, Now: w.clock})
}

// person creates a user with a personal wallet, and returns both ids.
func (w *world) person(name string) (int64, int64) {
	w.t.Helper()
	id := w.user(name)
	if err := w.wallets.EnsurePersonal(w.t.Context(), id); err != nil {
		w.t.Fatal(err)
	}
	ws, err := w.wallets.List(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return id, ws[0].ID
}

// device subscribes a device of the user at path of the push service.
func (w *world) device(userID int64, path, lang string) {
	w.t.Helper()
	sub := serviceSub(w.svc, path)
	if _, err := w.store.Subscribe(w.t.Context(), userID, w.sessions[userID], sub, lang, "test"); err != nil {
		w.t.Fatal(err)
	}
}

// Codes of the cards, which no notification may hold.
const (
	testNumber = "6280 1234 5678 9012"
	testPIN    = "4321"
)

// card creates a card expiring on the day, with codes.
func (w *world) card(userID, walletID int64, kind card.Kind, brand, label string, expires time.Time) int64 {
	w.t.Helper()
	in := card.Input{
		WalletID: walletID, Kind: kind, Brand: brand, Label: label, ExpiresOn: expires,
		Number: testNumber, PIN: testPIN, BarcodeFormat: barcode.Code128, BarcodeValue: "BARCODE-VALUE-77",
	}
	if kind != card.Loyalty {
		in.FaceValue = 5000
	}
	id, err := w.cards.Create(w.t.Context(), userID, in)
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

// sent is a notification received by the device at a path.
type sent struct {
	path string
	n    Notification
}

// received returns the notifications received since the start, decrypted,
// and checks that none holds a code.
func (w *world) received() []sent {
	w.t.Helper()
	var all []sent
	for _, m := range w.svc.Messages() {
		if m.Err != nil {
			w.t.Fatalf("message to %s: %v", m.Path, m.Err)
		}
		for _, code := range []string{testNumber, card.Normalize(testNumber), "9012", testPIN, "BARCODE-VALUE-77"} {
			if strings.Contains(string(m.Payload), code) {
				w.t.Errorf("the payload holds a code: %s", m.Payload)
			}
		}
		var fields map[string]any
		if err := json.Unmarshal(m.Payload, &fields); err != nil {
			w.t.Fatal(err)
		}
		for k := range fields {
			if !slices.Contains([]string{"title", "body", "url", "tag", "lang"}, k) {
				w.t.Errorf("unexpected field %q in %s", k, m.Payload)
			}
		}
		var n Notification
		_ = json.Unmarshal(m.Payload, &n)
		all = append(all, sent{m.Path, n})
	}
	return all
}

func (w *world) send() Report {
	w.t.Helper()
	r, err := w.reminders.Send(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// shared creates a wallet of the owner with members, and returns its id.
func (w *world) shared(owner int64, members ...int64) int64 {
	w.t.Helper()
	ctx := w.t.Context()
	id, err := w.wallets.Create(ctx, owner, "Foyer")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, member := range members {
		token, err := w.wallets.CreateInvite(ctx, owner, id)
		if err != nil {
			w.t.Fatal(err)
		}
		if _, err := w.wallets.Join(ctx, member, token); err != nil {
			w.t.Fatal(err)
		}
	}
	return id
}

func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.db.ExecContext(w.t.Context(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

func note(id int64, title, body, lang string) Notification {
	return Notification{Title: title, Body: body, URL: "/cards/" + itoa(id), Tag: "card-" + itoa(id), Lang: lang}
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func TestSendReminders(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	alice, personal := w.person("Alice")
	bob, _ := w.person("Bob")
	carol, _ := w.person("Carol")
	dave, _ := w.person("Dave")
	erin, _ := w.person("Erin")
	w.exec("UPDATE users SET locale = 'en' WHERE id = $1", bob)
	foyer := w.shared(alice, bob, carol, dave, erin)
	w.device(alice, "/alice", "fr-FR")
	w.device(bob, "/bob", "fr") // Bob's setting, English, wins.
	// Carol has no device: nothing for her.
	// Dave left the wallet, Erin is disabled: nothing for them.
	w.device(dave, "/dave", "fr")
	w.device(erin, "/erin", "fr")
	if _, err := w.wallets.Leave(ctx, dave, foyer); err != nil {
		t.Fatal(err)
	}
	w.exec("UPDATE users SET disabled_at = $1 WHERE id = $2", w.clock(), erin)

	// Today is 2026-12-01 in Paris.
	in7 := w.card(alice, foyer, card.Gift, "Fnac", "", day(2026, 12, 8))
	in30 := w.card(alice, personal, card.Voucher, "Decathlon", "", day(2026, 12, 31))
	w.card(alice, personal, card.Gift, "Ikea", "", day(2027, 1, 10)) // 40 days
	tomorrow := w.card(alice, personal, card.Gift, "Cultura", "Noël", day(2026, 12, 2))
	// 8 days: J-7 tomorrow rather than J-30 today.
	late := w.card(alice, personal, card.Gift, "Boulanger", "", day(2026, 12, 9))
	w.card(alice, personal, card.Gift, "Expired", "", day(2026, 11, 30))
	w.card(alice, personal, card.Gift, "Long expired", "", day(2025, 1, 1))
	w.card(alice, personal, card.Gift, "None", "", time.Time{})
	// A loyalty card keeps no expiry date.
	w.card(alice, personal, card.Loyalty, "Loyalty", "", day(2026, 12, 3))
	spent := w.card(alice, personal, card.Gift, "Spent", "", day(2026, 12, 2))
	if _, _, err := w.cards.Spend(ctx, alice, spent, card.Spending{Amount: 5000, On: day(2026, 11, 20)}); err != nil {
		t.Fatal(err)
	}
	used := w.card(alice, personal, card.Voucher, "Used", "", day(2026, 12, 2))
	if err := w.cards.SetUsed(ctx, alice, used, true); err != nil {
		t.Fatal(err)
	}
	archived := w.card(alice, personal, card.Gift, "Archived", "", day(2026, 12, 2))
	if err := w.cards.SetArchived(ctx, alice, archived, true); err != nil {
		t.Fatal(err)
	}

	if r := w.send(); r != (Report{Due: 4, Sent: 4}) {
		t.Errorf("report = %+v", r)
	}
	got := map[string]Notification{}
	for _, s := range w.received() {
		got[s.path+" "+s.n.Tag] = s.n
	}
	want := map[string]Notification{
		"/alice card-" + itoa(in7):      note(in7, "Fnac", "Expire dans 7 jours", "fr"),
		"/alice card-" + itoa(in30):     note(in30, "Decathlon", "Expire dans 30 jours", "fr"),
		"/alice card-" + itoa(tomorrow): note(tomorrow, "Cultura", "Noël · Expire demain", "fr"),
		"/bob card-" + itoa(in7):        note(in7, "Fnac", "Expires in 7 days", "en"),
	}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("%s: got %+v, want %+v", k, got[k], n)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d notifications, want %d: %v", len(got), len(want), got)
	}
	for _, s := range w.svc.Messages() {
		var n Notification
		_ = json.Unmarshal(s.Payload, &n)
		for name, want := range map[string]string{"Ttl": "43200", "Urgency": "normal", "Topic": n.Tag} {
			if v := s.Header.Get(name); v != want {
				t.Errorf("%s = %q, want %q", name, v, want)
			}
		}
	}

	// Idempotent: again, or from another instance, nothing goes twice.
	if r := w.send(); r != (Report{}) {
		t.Errorf("second run: %+v", r)
	}
	if r, err := w.instance(w.reminders.i18n).Send(ctx); err != nil || r != (Report{}) {
		t.Errorf("other instance: %+v, %v", r, err)
	}
	if n := len(w.svc.Messages()); n != 4 {
		t.Errorf("%d messages, want 4", n)
	}

	// The next day: J-7 of the late card, nothing else.
	w.setNow(time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
	if r := w.send(); r != (Report{Due: 1, Sent: 1}) {
		t.Errorf("next day: %+v", r)
	}
	if s := w.received()[4]; s.n != note(late, "Boulanger", "Expire dans 7 jours", "fr") {
		t.Errorf("next day: %+v", s)
	}

	// Six days later, in the evening: J-1 of the card of the shared
	// wallet; the late card, 2 days left, waits for its J-1.
	w.setNow(time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC))
	if r := w.send(); r != (Report{Due: 2, Sent: 2}) {
		t.Errorf("J-1 run: %+v", r)
	}
	last := map[string]string{}
	for _, s := range w.received()[5:] {
		last[s.path] = s.n.Body
	}
	if last["/alice"] != "Expire demain" || last["/bob"] != "Expires tomorrow" {
		t.Errorf("J-1 bodies = %v", last)
	}

	// A new expiry date gets new reminders.
	w.exec("UPDATE cards SET expires_on = $1 WHERE id = $2", day(2026, 12, 14), in7)
	if r := w.send(); r != (Report{Due: 2, Sent: 2}) {
		t.Errorf("after a new expiry date: %+v", r)
	}
}

func TestRemindersFollowThePrefs(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	if err := w.store.SetPref(ctx, alice, 7, false); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetPref(ctx, alice, 30, false); err != nil {
		t.Fatal(err)
	}
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	if r := w.send(); r != (Report{}) {
		t.Errorf("J-7 off: %+v", r)
	}
	w.setNow(time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC))
	if r := w.send(); r != (Report{Due: 1, Sent: 1}) {
		t.Errorf("J-1: %+v", r)
	}
	if err := w.store.SetPref(ctx, alice, 1, false); err != nil {
		t.Fatal(err)
	}
	w.card(alice, personal, card.Gift, "Cultura", "", day(2026, 12, 8))
	if r := w.send(); r != (Report{}) {
		t.Errorf("all off: %+v", r)
	}
}

// TestChangingThePrefsDoesNotSendAgain checks that a card gets one
// reminder at a time: turning a threshold off, then on, after its
// reminder sends no other one.
func TestChangingThePrefsDoesNotSendAgain(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	if r := w.send(); r != (Report{Due: 1, Sent: 1}) {
		t.Fatalf("J-7: %+v", r)
	}
	// J-7 off: 6 days left would be J-30, which comes before J-7.
	if err := w.store.SetPref(ctx, alice, 7, false); err != nil {
		t.Fatal(err)
	}
	w.setNow(time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
	if r := w.send(); r != (Report{}) {
		t.Errorf("J-7 off: %+v", r)
	}
	if err := w.store.SetPref(ctx, alice, 7, true); err != nil {
		t.Fatal(err)
	}
	if r := w.send(); r != (Report{}) {
		t.Errorf("J-7 on again: %+v", r)
	}
	if n := len(w.svc.Messages()); n != 1 {
		t.Errorf("%d messages, want 1", n)
	}
}

// paths counts the messages by path of the push service.
func (w *world) paths() map[string]int {
	paths := map[string]int{}
	for _, m := range w.svc.Messages() {
		paths[m.Path]++
	}
	return paths
}

func TestRemindersOfGoneAndFailingDevices(t *testing.T) {
	w := newWorld(t)
	alice, personal := w.person("Alice")
	w.device(alice, "/phone", "fr")
	w.device(alice, "/old", "fr")
	w.svc.SetStatus("/old", http.StatusGone)
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	w.card(alice, personal, card.Gift, "Cultura", "", day(2026, 12, 31))
	if r := w.send(); r != (Report{Due: 2, Sent: 2}) {
		t.Errorf("report = %+v", r)
	}
	// The gone device got one message, then was deleted.
	if got := w.paths(); got["/old"] != 1 || got["/phone"] != 2 {
		t.Errorf("messages by device = %v", got)
	}
	if ds, _ := w.store.Devices(t.Context(), alice); len(ds) != 1 {
		t.Errorf("%d devices left, want 1", len(ds))
	}

	// A push service that fails: one try in the run, and the reminders go
	// again at the next run.
	w.svc.SetStatus("/phone", http.StatusServiceUnavailable)
	w.card(alice, personal, card.Gift, "Ikea", "", day(2026, 12, 8))
	w.card(alice, personal, card.Gift, "Boulanger", "", day(2026, 12, 31))
	if r := w.send(); r != (Report{Due: 2, Failed: 2}) {
		t.Errorf("failing: %+v", r)
	}
	if got := w.paths(); got["/phone"] != 3 {
		t.Errorf("%d messages to the failing device in the run, want 1", got["/phone"]-2)
	}
	w.svc.SetStatus("/phone", http.StatusCreated)
	if r := w.send(); r != (Report{Due: 2, Sent: 2}) {
		t.Errorf("next run: %+v", r)
	}
}

// TestRemindersOfTwoInstances checks that two instances sending at the same
// time send each reminder once.
func TestRemindersOfTwoInstances(t *testing.T) {
	w := newWorld(t)
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	// J-1, J-7 (4 to 7 days) and J-30.
	for _, d := range []int{2, 5, 6, 7, 8, 31} {
		w.card(alice, personal, card.Gift, "Brand", "", day(2026, 12, d))
	}
	var wg sync.WaitGroup
	reports := make([]Report, 3)
	for i := range reports {
		r := w.instance(w.reminders.i18n)
		wg.Go(func() {
			rep, err := r.Send(t.Context())
			if err != nil {
				t.Error(err)
			}
			reports[i] = rep
		})
	}
	wg.Wait()
	total := 0
	for _, r := range reports {
		total += r.Sent
	}
	if total != 6 || len(w.svc.Messages()) != 6 {
		t.Errorf("%d reminders sent, %d messages, want 6", total, len(w.svc.Messages()))
	}
}

// claims counts the rows of notifications, and those delivered.
func (w *world) claims() (all, delivered int) {
	w.t.Helper()
	if err := w.db.QueryRowContext(w.t.Context(), "SELECT count(*), count(delivered_at) FROM notifications").Scan(&all, &delivered); err != nil {
		w.t.Fatal(err)
	}
	return all, delivered
}

// until waits for cond, at most 5 seconds.
func until(t *testing.T, cond func() bool) {
	t.Helper()
	for range 500 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// TestCancelledRunReleasesItsClaims checks that a run stopped while it
// sends releases the reminders not delivered, which the next run sends.
func TestCancelledRunReleasesItsClaims(t *testing.T) {
	w := newWorld(t)
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	release := w.svc.Hold("/alice")
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := w.reminders.Send(ctx)
		errc <- err
	}()
	until(t, func() bool { n, _ := w.claims(); return n == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if n, _ := w.claims(); n != 0 {
		t.Errorf("%d claims left", n)
	}
	release()
	if r := w.send(); r != (Report{Due: 1, Sent: 1}) {
		t.Errorf("next run: %+v", r)
	}
	if n, delivered := w.claims(); n != 1 || delivered != 1 {
		t.Errorf("%d claims, %d delivered, want 1 delivered", n, delivered)
	}
}

// TestStaleClaimsAreTakenAgain checks that the claim of an instance that
// stopped before delivering is taken again after leaseTTL.
func TestStaleClaimsAreTakenAgain(t *testing.T) {
	w := newWorld(t)
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	id := w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	w.exec(`INSERT INTO notifications (user_id, card_id, kind, threshold, expires_on, claimed_at)
VALUES ($1, $2, 'expiry', 7, $3, $4)`, alice, id, day(2026, 12, 8), w.clock().Add(-leaseTTL+time.Minute))
	if r := w.send(); r != (Report{}) {
		t.Errorf("claimed by another instance: %+v", r)
	}
	w.setNow(w.clock().Add(2 * time.Minute))
	if r := w.send(); r != (Report{Due: 1, Sent: 1}) {
		t.Errorf("stale claim: %+v", r)
	}
	if n, delivered := w.claims(); n != 1 || delivered != 1 {
		t.Errorf("%d claims, %d delivered", n, delivered)
	}
}

// runner drives Reminders.Run: each wait is sent to waits, and ends when
// fire receives.
type runner struct {
	waits  chan time.Duration
	fire   chan time.Time
	cancel func()
	done   chan struct{}
}

func (w *world) run() *runner {
	r := &runner{waits: make(chan time.Duration), fire: make(chan time.Time), done: make(chan struct{})}
	w.reminders.after = func(d time.Duration) <-chan time.Time {
		r.waits <- d
		return r.fire
	}
	ctx, cancel := context.WithCancel(w.t.Context())
	r.cancel = cancel
	go func() {
		defer close(r.done)
		w.reminders.Run(ctx)
	}()
	w.t.Cleanup(r.stop)
	return r
}

// at moves the clock to t and ends the current wait; it returns the next.
func (r *runner) at(w *world, t time.Time) time.Duration {
	w.setNow(t)
	r.fire <- time.Time{}
	return <-r.waits
}

func (r *runner) stop() {
	r.cancel()
	<-r.done
}

func TestRunSendsDailyAndAMissedRun(t *testing.T) {
	for _, tt := range []struct {
		name  string
		start time.Time
		// done tells that today's run completed before the start.
		done bool
		// atStart tells whether the reminders go at once.
		atStart bool
	}{
		{"started before 09:00", time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC), false, false},
		{"started after 09:00: the missed run", time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), false, true},
		{"started after today's run", time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC), true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.setNow(tt.start)
			if tt.done {
				if err := w.store.finishRun(t.Context(), day(2026, 12, 1), tt.start); err != nil {
					t.Fatal(err)
				}
			}
			alice, personal := w.person("Alice")
			w.device(alice, "/alice", "fr")
			w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
			w.card(alice, personal, card.Gift, "Cultura", "", day(2026, 12, 9))

			r := w.run()
			// The first wait comes after the run at start, if any.
			if d := <-r.waits; d != maxWait {
				t.Errorf("first wait %s, want %s", d, maxWait)
			}
			// On the 1st, Fnac (7 days) gets J-7; Cultura (8 days) waits
			// for its J-7 the next day.
			if n := len(w.svc.Messages()); (n == 1) != tt.atStart || n > 1 {
				t.Errorf("%d messages at start", n)
			}
			if tt.start.Hour() < 8 {
				if d := r.at(w, time.Date(2026, 12, 1, 7, 55, 0, 0, time.UTC)); d != 5*time.Minute {
					t.Errorf("wait %s, want the 5 minutes left", d)
				}
				if n := len(w.svc.Messages()); n != 0 {
					t.Errorf("%d messages before 09:00", n)
				}
				r.at(w, time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
				if n := len(w.svc.Messages()); n != 1 {
					t.Errorf("%d messages at 09:00, want 1", n)
				}
			}
			if ok, _ := w.store.ranOn(t.Context(), day(2026, 12, 1)); !ok {
				t.Error("the run of the 1st was not recorded")
			}
			// The 2nd: J-7 of Cultura; Fnac's J-7 too when the run of the
			// 1st was another instance's, before these cards.
			r.at(w, time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC))
			if n := len(w.svc.Messages()); n != 2 {
				t.Errorf("%d messages on the 2nd, want 2", n)
			}
			if ok, _ := w.store.ranOn(t.Context(), day(2026, 12, 2)); !ok {
				t.Error("the run of the 2nd was not recorded")
			}
		})
	}
}

// TestRunRetriesOnce checks that the reminders that reached no device go
// again an hour later, once.
func TestRunRetriesOnce(t *testing.T) {
	w := newWorld(t)
	w.setNow(time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC))
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	w.svc.SetStatus("/alice", http.StatusServiceUnavailable)
	r := w.run()
	<-r.waits
	nine := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	r.at(w, nine)
	if n := len(w.svc.Messages()); n != 1 {
		t.Fatalf("%d messages at 09:00, want 1", n)
	}
	// Still failing at 10:00: one more try, then none before tomorrow.
	r.at(w, nine.Add(retryAfter))
	if n := len(w.svc.Messages()); n != 2 {
		t.Errorf("%d messages after the retry, want 2", n)
	}
	r.at(w, nine.Add(3*retryAfter))
	if n := len(w.svc.Messages()); n != 2 {
		t.Errorf("%d messages, want no second retry", n)
	}
	// The next day, it goes.
	w.svc.SetStatus("/alice", http.StatusCreated)
	r.at(w, nine.Add(24*time.Hour))
	if got := w.paths(); got["/alice"] != 3 {
		t.Errorf("%d messages the next day, want 3", got["/alice"])
	}
	if all, delivered := w.claims(); all != 1 || delivered != 1 {
		t.Errorf("%d claims, %d delivered", all, delivered)
	}
}

// TestALongRunSkipsNoDay checks that a run ending after the next RunHour
// is followed at once by the run of that day.
func TestALongRunSkipsNoDay(t *testing.T) {
	w := newWorld(t)
	w.setNow(time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC))
	alice, personal := w.person("Alice")
	w.device(alice, "/alice", "fr")
	w.card(alice, personal, card.Gift, "Fnac", "", day(2026, 12, 8))
	w.card(alice, personal, card.Gift, "Cultura", "", day(2026, 12, 9))
	release := w.svc.Hold("/alice")
	defer release()
	r := w.run()
	<-r.waits
	w.setNow(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	r.fire <- time.Time{}
	until(t, func() bool { n, _ := w.claims(); return n == 1 })
	// The run is still sending at 09:30 the next day.
	w.setNow(time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC))
	release()
	<-r.waits
	got := map[string]bool{}
	for _, s := range w.received() {
		got[s.n.Title+" "+s.n.Body] = true
	}
	if len(got) != 2 || !got["Fnac Expire dans 7 jours"] || !got["Cultura Expire dans 7 jours"] {
		t.Errorf("messages = %v, want J-7 of both cards", got)
	}
}
