package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLanguageSwitchWithoutSession(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	login := b.page("/login?next=/wallets")
	for _, want := range []string{
		`<form class="lang-switch" method="post" action="/language" aria-label="Langue">`,
		`<input type="hidden" name="next" value="/login?next=/wallets">`,
		`<button class="lang-button" type="submit" name="lang" value="en" lang="en">English</button>`,
		`<button class="lang-button" type="submit" name="lang" value="fr" lang="fr">Français</button>`,
		`<button class="lang-button" type="submit" name="lang" value="" aria-current="true">Langue du navigateur</button>`,
	} {
		if !strings.Contains(login, want) {
			t.Errorf("login page without %q:\n%s", want, login)
		}
	}
	rec := b.post("/language", url.Values{"lang": {"en"}, "next": {"/login?next=/wallets"}})
	mustSee(t, rec, "/login?next=%2Fwallets")
	if c := setCookie(rec, "kartenn_lang"); c == nil || c.Value != "en" || !c.HttpOnly || c.Secure || c.Path != "/" ||
		c.SameSite != http.SameSiteLaxMode || c.MaxAge != 365*24*3600 {
		t.Errorf("language cookie = %+v", c)
	}
	rec = b.do(http.MethodGet, "/login", http.Header{"Accept-Language": {"fr"}})
	if body := rec.Body.String(); !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, `value="en" lang="en" aria-current="true"`) {
		t.Errorf("login page after choosing English:\n%s", body)
	}
	if vary := rec.Header().Values("Vary"); !strings.Contains(strings.Join(vary, ","), "Cookie") {
		t.Errorf("Vary = %v, want Cookie", vary)
	}
	// Back to the browser's language: the cookie goes.
	rec = b.post("/language", url.Values{"lang": {""}, "next": {"/login"}})
	mustSee(t, rec, "/login")
	if c := setCookie(rec, "kartenn_lang"); c == nil || c.MaxAge >= 0 {
		t.Errorf("language cookie = %+v, want it cleared", c)
	}
	if body := b.do(http.MethodGet, "/login", http.Header{"Accept-Language": {"fr"}}).Body.String(); !strings.Contains(body, `<html lang="fr">`) ||
		!strings.Contains(body, `value="" aria-current="true">Langue du navigateur`) {
		t.Errorf("login page after choosing the browser's language:\n%s", body)
	}
	// Not a language of the catalogs.
	if rec := b.post("/language", url.Values{"lang": {"de"}}); rec.Code != http.StatusNotFound {
		t.Errorf("unknown language: %d, want 404", rec.Code)
	}
}

func TestLanguageCookieOverHTTPS(t *testing.T) {
	b := newApp(t, appOptions{base: "https://cartes.example.org"}).browser(t)
	rec := b.post("/language", url.Values{"lang": {"en"}})
	if c := setCookie(rec, "__Host-kartenn_lang"); c == nil || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" {
		t.Errorf("language cookie = %+v, want a Secure __Host- cookie", c)
	}
	if body := b.do(http.MethodGet, "/login", nil).Body.String(); !strings.Contains(body, `<html lang="en">`) {
		t.Errorf("login page after choosing English:\n%s", body)
	}
}

func TestLanguageSwitchOfAUser(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	mustSee(t, alice.post("/language", url.Values{"lang": {"en"}, "next": {"/wallets"}}), "/wallets")
	var locale string
	if err := a.db.QueryRowContext(t.Context(), "SELECT locale FROM users WHERE name = 'Alice'").Scan(&locale); err != nil || locale != "en" {
		t.Errorf("locale = %q (%v), want en", locale, err)
	}
	// The setting of the user wins over the browser's language.
	rec := alice.do(http.MethodGet, "/wallets", http.Header{"Accept-Language": {"fr"}})
	if body := rec.Body.String(); !strings.Contains(body, `<html lang="en">`) || !strings.Contains(body, "Signed in as") {
		t.Errorf("wallets after choosing English:\n%s", body)
	}
	// Back to the browser's language: the setting goes.
	mustSee(t, alice.post("/language", url.Values{"lang": {""}, "next": {"/wallets"}}), "/wallets")
	var cleared *string
	if err := a.db.QueryRowContext(t.Context(), "SELECT locale FROM users WHERE name = 'Alice'").Scan(&cleared); err != nil || cleared != nil {
		t.Errorf("locale = %v (%v), want NULL", cleared, err)
	}
	if body := alice.do(http.MethodGet, "/wallets", http.Header{"Accept-Language": {"fr"}}).Body.String(); !strings.Contains(body, `<html lang="fr">`) {
		t.Errorf("wallets after choosing the browser's language:\n%s", body)
	}
	// Another site cannot change it.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/language", strings.NewReader("lang=fr"))
	cross := alice.send(req, http.Header{
		"Content-Type": {"application/x-www-form-urlencoded"}, "Sec-Fetch-Site": {"cross-site"},
	})
	if cross.Code != http.StatusForbidden {
		t.Errorf("cross-site change of language: %d, want 403", cross.Code)
	}
}

func TestBackTo(t *testing.T) {
	for next, want := range map[string]string{
		"":                         "/",
		"/cards/3":                 "/cards/3",
		"/?wallet=2":               "/?wallet=2",
		"https://example.org/":     "/",
		"//example.org/":           "/",
		"/login":                   "/login",
		"/login?next=/brands":      "/login?next=%2Fbrands",
		"/login?next=//evil.org":   "/login",
		"/login?next=/auth/logout": "/login",
		"/loginx":                  "/loginx",
		"/auth/logout":             "/",
	} {
		if got := backTo(next); got != want {
			t.Errorf("backTo(%q) = %q, want %q", next, got, want)
		}
	}
}
