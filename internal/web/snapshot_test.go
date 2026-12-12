package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// snapshot gets the offline copy of the browser's user.
func (b *browser) snapshot() offlineSnapshot {
	b.t.Helper()
	rec := b.do(http.MethodGet, "/offline/cards", http.Header{"Accept": {"application/json"}})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		b.t.Fatalf("snapshot: %d, %v\n%s", rec.Code, rec.Header(), rec.Body)
	}
	var s offlineSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		b.t.Fatal(err)
	}
	return s
}

func TestSnapshotNeedsASession(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	rec := b.do(http.MethodGet, "/offline/cards", nil)
	// 401, not the redirection to the login page of the other pages.
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("snapshot without session: %d, %v", rec.Code, rec.Header())
	}
	b.mustLogin()
	b.post("/auth/logout", nil)
	if rec := b.do(http.MethodGet, "/offline/cards", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("snapshot after logout: %d", rec.Code)
	}
}

func TestSnapshotHoldsTheActiveCards(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")
	gift := alice.createCard(giftForm(personal))
	loyalty := alice.createCard(url.Values{
		"kind": {"loyalty"}, "brand": {"Biocoop"}, "label": {"Famille"}, "number": {"LOYAL-42"}, "barcode_format": {"qr"},
		"wallet": {fmt.Sprint(personal)},
	})
	voucher := url.Values{
		"kind": {"voucher"}, "brand": {"Fnac"}, "face_value": {"10"}, "pin": {"9876"}, "barcode_format": {"none"},
		"wallet": {fmt.Sprint(personal)},
	}
	pinOnly := alice.createCard(voucher)
	used := alice.createCard(voucher)
	mustSee(t, alice.post(cardPath(used)+"/use", nil), cardPath(used))
	archived := alice.createCard(giftForm(personal))
	mustSee(t, alice.post(cardPath(archived)+"/archive", nil), cardPath(archived))
	expiredForm := giftForm(personal)
	expiredForm.Set("expires_on", "2026-11-30")
	expired := alice.createCard(expiredForm)
	noCodes := alice.createCard(url.Values{
		"kind": {"gift"}, "brand": {"Ikea"}, "face_value": {"20"}, "barcode_format": {"none"}, "wallet": {fmt.Sprint(personal)},
	})

	s := alice.snapshot()
	if s.User == 0 || s.Count != "3 cartes" || !strings.HasSuffix(s.Updated, " du 01/12/2026 à 09:30") {
		t.Errorf("snapshot %d, %q, %q", s.User, s.Count, s.Updated)
	}
	got := map[int64]offlineCard{}
	for _, c := range s.Cards {
		got[c.ID] = c
	}
	for _, id := range []int64{used, archived, expired, noCodes} {
		if _, ok := got[id]; ok {
			t.Errorf("card %d is not active, but in the snapshot", id)
		}
	}
	color := regexp.MustCompile(`^#[0-9a-f]{6}$`)

	g := got[gift]
	if g.Kind != "gift" || g.Brand != "Ikea" || !color.MatchString(g.Color) || !color.MatchString(g.OnColor) ||
		g.Wallet != "Personnel" || g.Balance != 3000 || g.FaceValue != 3000 || g.ExpiresOn != "2027-11-04" ||
		g.Amount != "30,00\u00a0€" || g.Sub != "exp. 04/11/2027" ||
		g.Last4 != "6789" || g.Number != testNumber || g.NumberGroups != "1234 5678 9012 3456 789" || g.PIN != testPIN ||
		g.BarcodeFormat != "code128" || g.BarcodeValue != testNumber || !barcodeOf(gift, 1).MatchString(g.Barcode) ||
		g.BarcodeAlt != "Code-barres Code 128 de la carte" || g.Square {
		t.Errorf("gift card %+v", g)
	}
	l := got[loyalty]
	if l.Kind != "loyalty" || l.Amount != "" || l.Sub != "Famille · Carte de fidélité" ||
		l.Number != "LOYAL-42" || l.PIN != "" || !l.Square || l.ExpiresOn != "" {
		t.Errorf("loyalty card %+v", l)
	}
	v := got[pinOnly]
	if v.Amount != "10,00\u00a0€" || v.PIN != "9876" || v.Number != "" || v.Barcode != "" || v.BarcodeFormat != "" {
		t.Errorf("voucher %+v", v)
	}
	// The barcode of the snapshot is the card's.
	if rec := alice.do(http.MethodGet, g.Barcode, nil); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("barcode %s: %d", g.Barcode, rec.Code)
	}

	// One line per copy names its cards, never their codes.
	sent := regexp.MustCompile(`msg="offline copy sent" user=\d+ count=3 cards="\[(\d+) (\d+) (\d+)\]"`).FindAllStringSubmatch(logs.String(), -1)
	if len(sent) != 1 || strings.Contains(logs.String(), "view=offline") {
		t.Errorf("offline copy logged %d times, want once:\n%s", len(sent), logs.String())
	} else if ids := strings.Join(sent[0][1:], " "); !strings.Contains(ids, fmt.Sprint(gift)) || !strings.Contains(ids, fmt.Sprint(loyalty)) {
		t.Errorf("logged cards %s", ids)
	}
	for _, secret := range []string{testNumber, testPIN, "LOYAL-42", "9876"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the logs hold %q", secret)
		}
	}

	// An edit changes the URL of the barcode, which the device fetches again.
	form := giftForm(personal)
	form.Set("version", "1")
	form.Set("barcode_format", "qr")
	mustSee(t, alice.post(cardPath(gift), form), cardPath(gift))
	for _, c := range alice.snapshot().Cards {
		if c.ID == gift && (!barcodeOf(gift, 2).MatchString(c.Barcode) || c.Barcode[:len(c.Barcode)-1] != g.Barcode[:len(g.Barcode)-1] || !c.Square) {
			t.Errorf("after the edit: %+v", c)
		}
	}
}

// barcodeOf matches the URL of the barcode of card id at version in the
// offline copy.
func barcodeOf(id int64, version int) *regexp.Regexp {
	return regexp.MustCompile(fmt.Sprintf(`^/cards/%d/barcode\?v=[0-9a-z]+\.%d$`, id, version))
}

// TestSnapshotBarcodeOfAReusedCardID checks that a card that gets the id of
// a deleted one never gets the URL of its barcode in the offline copy:
// the device would show the deleted card's barcode at the checkout.
func TestSnapshotBarcodeOfAReusedCardID(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")
	old := alice.createCard(giftForm(personal))
	before := alice.snapshot().Cards[0].Barcode
	mustSee(t, alice.post(cardPath(old)+"/delete", nil), "/")
	a.clock.Add(time.Second)
	form := giftForm(personal)
	form.Set("number", "9999 8888 7777 6666")
	id := alice.createCard(form)
	if id != old {
		t.Fatalf("card id %d, want the deleted %d: the test relies on SQLite reusing it", id, old)
	}
	after := alice.snapshot().Cards[0].Barcode
	if !barcodeOf(id, 1).MatchString(before) || !barcodeOf(id, 1).MatchString(after) || before == after {
		t.Errorf("barcode URL of the deleted card %q, of the new one %q", before, after)
	}
	for _, code := range []string{"1234", "9999", "8888"} {
		if strings.Contains(after, code) {
			t.Errorf("barcode URL %q holds a code", after)
		}
	}
}

func TestSnapshotFollowsTheWallets(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	foyer := alice.createWallet("Foyer")
	shared := alice.createCard(giftForm(foyer))
	alice.createCard(giftForm(a.personalID(t, "Alice")))
	bob := a.loginAs(t, "Bob")
	if s := bob.snapshot(); len(s.Cards) != 0 || s.Count != "0 carte" {
		t.Fatalf("Bob sees %+v", s)
	}
	bob.join(alice.invite(foyer))
	s := bob.snapshot()
	if len(s.Cards) != 1 || s.Cards[0].ID != shared || s.Cards[0].Wallet != "Foyer" {
		t.Fatalf("Bob, member of Foyer, sees %+v", s.Cards)
	}
	en := bob.do(http.MethodGet, "/offline/cards", http.Header{"Accept-Language": {"en"}}).Body.String()
	if !strings.Contains(en, `"count":"1 card"`) || !strings.Contains(en, `"sub":"exp. 4 Nov 2027"`) {
		t.Errorf("snapshot in English: %s", en)
	}
}

func TestSettingsPage(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	if rec := b.do(http.MethodGet, "/settings", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("settings without login: %d", rec.Code)
	}
	b.mustLogin()
	page := b.page("/settings")
	for _, want := range []string{
		"<title>Réglages · Kartenn</title>", `href="/settings" title="Réglages" aria-current="page"`,
		`role="switch" aria-checked="false"`, `data-offline-switch hidden`, "Demande JavaScript.",
		`data-off="Désactivées sur cet `, "n’est pas chiffrée", `action="/auth/logout"`,
		"Se déconnecter et effacer les cartes hors ligne", `/js/settings.js"></script>`, `data-user="`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("settings page without %q:\n%s", want, page)
		}
	}
}

func TestPagesTellTheSessionToTheScripts(t *testing.T) {
	browser := newApp(t, appOptions{}).browser(t)
	if login := browser.page("/login"); !strings.Contains(login, "<body data-signed-out>") {
		t.Errorf("login page without data-signed-out:\n%s", login)
	}
	if offline := browser.page("/offline"); strings.Contains(offline, "data-signed-out") || strings.Contains(offline, "data-user") {
		t.Errorf("offline page with a session state:\n%s", offline)
	}
	browser.mustLogin()
	if home := browser.page("/"); !regexp.MustCompile(`<body data-user="\d+">`).MatchString(home) {
		t.Errorf("home without data-user:\n%s", home)
	}
}

func TestOfflinePageHoldsTheTextsOfTheScripts(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	page := b.page("/offline")
	for _, want := range []string{
		"<title>Hors ligne · Kartenn</title>", "Pas de réseau", "activez « Cartes hors ligne »",
		`data-offline-cards hidden`, `data-offline-card-view hidden`, "Hors ligne · lecture seule",
		"Cette carte n’est pas dans la ", "Cette carte a expiré.", `data-copy="codes-number"`, `aria-label="Retour aux cartes"`,
		`<template data-offline-card>`, `/js/offline.js"></script>`, `data-wake-script="/static/`, `data-offline-wake hidden`, `/js/copy.js" defer>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("offline page without %q:\n%s", want, page)
		}
	}
	// Read only: no form, no spending.
	for _, bad := range []string{"<form", "/spend", "/use"} {
		if strings.Contains(page, bad) {
			t.Errorf("offline page with %q", bad)
		}
	}
}

// TestScriptsFindTheirElements checks that every data attribute the
// scripts of the offline features look for is in their page: the scripts
// cannot run in the tests.
func TestScriptsFindTheirElements(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	offline := b.page("/offline")
	b.mustLogin()
	settings := b.page("/settings")
	hook := regexp.MustCompile(`field\(\w+, "([a-z-]+)"\)|\[data-([a-z-]+)\]|data-field="\$\{name\}"`)
	for script, page := range map[string]string{"js/offline.js": offline, "js/settings.js": settings} {
		src, err := fs.ReadFile(embedded, "static/"+script)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, m := range hook.FindAllStringSubmatch(string(src), -1) {
			name := m[1] + m[2]
			if name == "" {
				continue
			}
			found++
			if !regexp.MustCompile(`\sdata-` + name + `[\s=>]`).MatchString(page) {
				t.Errorf("%s looks for data-%s, which its page lacks", script, name)
			}
		}
		if found < 3 {
			t.Errorf("%s: %d hooks found, the pattern is out of date", script, found)
		}
	}
	for _, name := range []string{"brand", "sub", "amount", "last4", "wallet"} {
		if !strings.Contains(offline, `data-field="`+name+`"`) {
			t.Errorf("the card template of the offline page lacks %s", name)
		}
	}
	if !strings.Contains(offline, `data-offline data-expired="Cette carte a expiré."`) {
		t.Error("the offline page lacks the text expired of offline.js")
	}
	for _, text := range []string{"off", "pending", "error", "unsupported"} {
		if !strings.Contains(settings, ` data-`+text+`="`) {
			t.Errorf("the settings page lacks the text %s of settings.js", text)
		}
	}
}
