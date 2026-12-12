package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/auth"
	"github.com/Aohzan/kartenn/internal/auth/authtest"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/notify"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
	"github.com/Aohzan/kartenn/internal/webpush/webpushtest"
)

func newDB(t *testing.T) *sql.DB {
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
	return database
}

// clock is the settable time of the app and of the provider.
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

// app is a server whose users log in at a fake provider.
type app struct {
	h        http.Handler
	provider *authtest.Provider
	db       *sql.DB
	clock    *clock
	i18n     *i18n.Bundle
	// push is the push service of the devices, nil without a key.
	push *webpushtest.Service
}

type appOptions struct {
	base    string // base URL, http://localhost:8080 by default
	secret  string // client secret, the provider's by default
	issuer  string // issuer, the provider's by default
	version string
	logout  string // KARTENN_OIDC_LOGOUT_URL, none by default
	// timeZone of the dates shown, UTC by default.
	timeZone *time.Location
	// noKey runs the app without KARTENN_ENCRYPTION_KEY.
	noKey bool
}

// testKey is the KARTENN_ENCRYPTION_KEY of the tests.
var testKey = []byte("kartenn-test-key-0123456789abcde")

func newApp(t *testing.T, o appOptions) *app {
	t.Helper()
	if o.base == "" {
		o.base = "http://localhost:8080"
	}
	if o.secret == "" {
		o.secret = authtest.ClientSecret
	}
	a := &app{
		provider: authtest.NewProvider(t),
		db:       newDB(t),
		clock:    &clock{t: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)},
	}
	if o.issuer == "" {
		o.issuer = a.provider.URL
	}
	a.provider.SetNow(a.clock.Now)
	base, err := url.Parse(o.base)
	if err != nil {
		t.Fatal(err)
	}
	oidc, err := auth.NewOIDC(auth.OIDCConfig{
		Issuer:       o.issuer,
		ClientID:     authtest.ClientID,
		ClientSecret: o.secret,
		RedirectURL:  base.JoinPath("/auth/callback").String(),
		Now:          a.clock.Now,
		// Used only when the provider announces an end_session_endpoint.
		PostLogoutRedirectURL: base.JoinPath("/login").String(),
		FallbackLogoutURL:     o.logout,
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.i18n, err = i18n.Load(); err != nil {
		t.Fatal(err)
	}
	var keys *secret.Keyring
	if !o.noKey {
		if keys, err = secret.NewKeyring(testKey); err != nil {
			t.Fatal(err)
		}
	}
	var push *notify.Push
	if keys != nil {
		a.push = webpushtest.NewService(t)
		push, err = notify.NewPush(t.Context(), notify.NewStore(a.db, keys, a.clock.Now),
			notify.PushOptions{BaseURL: base, HTTP: a.push.Client(), Now: a.clock.Now})
		if err != nil {
			t.Fatal(err)
		}
	}
	a.h = newTestServer(t, Options{
		Version: o.version, BaseURL: base, I18n: a.i18n,
		Users: auth.NewStore(a.db, a.clock.Now), Wallets: wallet.NewStore(a.db, a.clock.Now),
		Cards:    card.NewStore(a.db, keys, a.clock.Now).WithFiles(filepath.Join(t.TempDir(), "attachments")),
		Catalog:  catalog.NewStore(a.db, a.clock.Now),
		APIKeys:  apikey.NewStore(a.db, a.clock.Now),
		TimeZone: o.timeZone, Now: a.clock.Now, OIDC: oidc, Push: push,
	})
	return a
}

// browser keeps the cookies the app sets, as a browser would.
type browser struct {
	t       *testing.T
	app     *app
	cookies map[string]*http.Cookie
}

func (a *app) browser(t *testing.T) *browser {
	return &browser{t: t, app: a, cookies: map[string]*http.Cookie{}}
}

// do sends a request to the app with the cookies, and keeps the new ones.
func (b *browser) do(method, target string, header http.Header) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.send(httptest.NewRequestWithContext(b.t.Context(), method, target, nil), header)
}

// send sends req to the app with the cookies and header, and keeps the new
// cookies.
func (b *browser) send(req *http.Request, header http.Header) *httptest.ResponseRecorder {
	b.t.Helper()
	for _, c := range b.cookies {
		req.Header.Add("Cookie", c.Name+"="+c.Value)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	b.app.h.ServeHTTP(rec, req)
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		} else {
			b.cookies[c.Name] = c
		}
	}
	return rec
}

// startLogin starts a login and returns the provider's authorization URL.
func (b *browser) startLogin(next string) *url.URL {
	b.t.Helper()
	target := "/auth/login"
	if next != "" {
		target += "?next=" + url.QueryEscape(next)
	}
	rec := b.do(http.MethodGet, target, nil)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || err != nil || !strings.HasPrefix(loc.String(), b.app.provider.URL+"/auth?") {
		b.t.Fatalf("start login: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	return loc
}

// authorize logs in at the provider and returns the callback it redirects
// to, as a local path and query.
func (b *browser) authorize(authURL *url.URL) string {
	b.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(b.t.Context(), http.MethodGet, authURL.String(), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	_ = resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || callback.Path != "/auth/callback" {
		b.t.Fatalf("provider: %s to %q", resp.Status, resp.Header.Get("Location"))
	}
	return callback.RequestURI()
}

// login runs the whole flow and returns the app's answer to the callback.
func (b *browser) login(next string) *httptest.ResponseRecorder {
	b.t.Helper()
	return b.do(http.MethodGet, b.authorize(b.startLogin(next)), nil)
}

func (b *browser) mustLogin() {
	b.t.Helper()
	if rec := b.login(""); rec.Code != http.StatusSeeOther {
		b.t.Fatalf("login: %d\n%s", rec.Code, rec.Body)
	}
}

// loginCookies returns the login attempt cookies the browser holds.
func (b *browser) loginCookies() []*http.Cookie {
	var out []*http.Cookie
	for name, c := range b.cookies {
		if strings.HasPrefix(strings.TrimPrefix(name, "__Host-"), "kartenn_login_") {
			out = append(out, c)
		}
	}
	return out
}

// setCookie returns the Set-Cookie of name in rec, or nil.
func setCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range (&http.Response{Header: rec.Header()}).Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestLoginFlow(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)

	rec := b.do(http.MethodGet, "/?tab=2", nil)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/login?next=%2F%3Ftab%3D2" {
		t.Fatalf("anonymous home: %d to %q, want the login page", rec.Code, loc)
	}
	if loc := b.do(http.MethodGet, "/", nil).Header().Get("Location"); loc != "/login" {
		t.Errorf("anonymous home: to %q, want /login without next", loc)
	}

	page := b.do(http.MethodGet, "/login?next=%2F%3Ftab%3D2", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK ||
		!strings.Contains(body, `href="/auth/login?next=%2F%3Ftab%3D2"`) ||
		!strings.Contains(body, "Se connecter avec 127.0.0.1") ||
		!strings.Contains(body, "Instance localhost:8080") {
		t.Fatalf("login page: %d\n%s", page.Code, body)
	}

	authURL := b.startLogin("/?tab=2")
	login := b.cookies["kartenn_login_"+authURL.Query().Get("state")]
	if login == nil || !login.HttpOnly || login.Secure || login.SameSite != http.SameSiteLaxMode || login.MaxAge != int(loginTTL.Seconds()) {
		t.Errorf("login cookie = %+v", login)
	}
	q := authURL.Query()
	if q.Get("redirect_uri") != "http://localhost:8080/auth/callback" || q.Get("code_challenge_method") != "S256" ||
		q.Get("state") == "" || q.Get("nonce") == "" || !strings.Contains(q.Get("scope"), "openid") {
		t.Errorf("authorization request: %v", q)
	}

	rec = b.do(http.MethodGet, b.authorize(authURL), nil)
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/?tab=2" {
		t.Fatalf("callback: %d to %q, want the requested page\n%s", rec.Code, loc, rec.Body)
	}
	session := setCookie(rec, "kartenn_session")
	if session == nil || !session.HttpOnly || session.Secure || session.SameSite != http.SameSiteLaxMode ||
		session.Path != "/" || session.MaxAge != int(auth.SessionTTL.Seconds()) {
		t.Errorf("session cookie = %+v", session)
	}
	if len(b.loginCookies()) != 0 {
		t.Error("the login cookie must be cleared after the callback")
	}

	home := b.do(http.MethodGet, "/", nil)
	if body := home.Body.String(); home.Code != http.StatusOK || !strings.Contains(body, "Bonjour, Alice") ||
		!strings.Contains(body, `<form class="session" method="post" action="/auth/logout">`) ||
		!strings.Contains(body, `Connecté en tant que <a href="/settings" title="Réglages">`+authtest.Name+`</a>`) ||
		!strings.Contains(body, `<button class="button-ghost" type="submit">Se déconnecter</button>`) {
		t.Fatalf("home: %d\n%s", home.Code, body)
	}
	if loc := b.do(http.MethodGet, "/login?next=/?tab=3", nil).Header().Get("Location"); loc != "/?tab=3" {
		t.Errorf("login page when logged in: to %q, want the next page", loc)
	}

	var issuer, sub, email, name string
	err := a.db.QueryRowContext(t.Context(), "SELECT oidc_issuer, oidc_sub, email, name FROM users").Scan(&issuer, &sub, &email, &name)
	if err != nil || issuer != a.provider.URL || sub != authtest.Subject || email != authtest.Email || name != authtest.Name {
		t.Errorf("user = %s %s %s %s (%v)", issuer, sub, email, name, err)
	}

	// A new login updates the user rather than adding one.
	a.provider.SetClaims(func(c map[string]any) { c["name"] = "Alice B." })
	b.mustLogin()
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*), max(name) FROM users").Scan(&n, &name); err != nil || n != 1 || name != "Alice B." {
		t.Errorf("after a second login: %d users, name %q (%v)", n, name, err)
	}
}

func TestLoginOverHTTPSUsesSecureHostCookies(t *testing.T) {
	b := newApp(t, appOptions{base: "https://cartes.example.org"}).browser(t)
	authURL := b.startLogin("")
	if c := b.cookies["__Host-kartenn_login_"+authURL.Query().Get("state")]; c == nil || !c.Secure || c.Path != "/" {
		t.Errorf("login cookie = %+v, want a Secure __Host- cookie", c)
	}
	if got := authURL.Query().Get("redirect_uri"); got != "https://cartes.example.org/auth/callback" {
		t.Errorf("redirect_uri = %q", got)
	}
	rec := b.do(http.MethodGet, b.authorize(authURL), nil)
	if c := setCookie(rec, "__Host-kartenn_session"); c == nil || !c.Secure || !c.HttpOnly {
		t.Fatalf("session cookie = %+v, want a Secure __Host- cookie\n%s", c, rec.Body)
	}
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusOK {
		t.Errorf("home: %d", rec.Code)
	}
}

func TestCallbackErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		opts   appOptions
		claims func(c map[string]any, now time.Time)
		// callback changes the callback path and query, or the cookies.
		callback func(b *browser, callback string) string
		status   int
		key      string
		// lost: the callback matches no attempt of this browser, whose
		// requested page is then unknown.
		lost bool
	}{
		"bad state": {
			callback: func(_ *browser, callback string) string {
				u, _ := url.Parse(callback)
				q := u.Query()
				q.Set("state", "forged")
				u.RawQuery = q.Encode()
				return u.RequestURI()
			},
			status: http.StatusBadRequest, key: "login.error.state", lost: true,
		},
		"no login cookie": {
			callback: func(b *browser, callback string) string {
				for _, c := range b.loginCookies() {
					delete(b.cookies, c.Name)
				}
				return callback
			},
			status: http.StatusBadRequest, key: "login.error.state", lost: true,
		},
		"bad nonce": {
			claims: func(c map[string]any, _ time.Time) { c["nonce"] = "other" },
			status: http.StatusBadRequest, key: "login.error.invalid",
		},
		"expired token": {
			claims: func(c map[string]any, now time.Time) { c["exp"] = now.Add(-time.Second).Unix() },
			status: http.StatusBadRequest, key: "login.error.invalid",
		},
		"denied by the provider": {
			callback: func(_ *browser, callback string) string {
				u, _ := url.Parse(callback)
				return "/auth/callback?error=access_denied&state=" + url.QueryEscape(u.Query().Get("state"))
			},
			status: http.StatusForbidden, key: "login.error.denied",
		},
		"wrong client secret": {
			opts:   appOptions{secret: "wrong"},
			status: http.StatusBadGateway, key: "login.error.unavailable",
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newApp(t, tt.opts)
			if tt.claims != nil {
				a.provider.SetClaims(func(c map[string]any) { tt.claims(c, a.clock.Now()) })
			}
			b := a.browser(t)
			callback := b.authorize(b.startLogin("/?tab=2"))
			if tt.callback != nil {
				callback = tt.callback(b, callback)
			}
			rec := b.do(http.MethodGet, callback, nil)
			want := a.i18n.Locale("fr").T(tt.key)
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("got %d, want %d with %q\n%s", rec.Code, tt.status, want, rec.Body)
			}
			if setCookie(rec, "kartenn_session") != nil {
				t.Error("a failed login must open no session")
			}
			// The requested page is kept in the login cookie, used once.
			if !tt.lost && !strings.Contains(rec.Body.String(), `href="/auth/login?next=`) {
				t.Error("the login button must keep the requested page")
			}
			if !tt.lost && len(b.loginCookies()) != 0 {
				t.Error("a failed login must clear its login cookie")
			}
			if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
				t.Errorf("home after a failed login: %d, want a redirection to the login page", rec.Code)
			}
		})
	}
}

func TestLoginOfADisabledUser(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	if _, err := a.db.ExecContext(t.Context(), "UPDATE users SET disabled_at = $1", a.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("session of a disabled user: %d, want a redirection to the login page", rec.Code)
	}
	rec := b.login("")
	if want := a.i18n.Locale("fr").T("login.error.disabled"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("login of a disabled user: %d\n%s", rec.Code, rec.Body)
	}
}

func TestLoginWhenTheProviderIsDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	a := newApp(t, appOptions{issuer: down.URL})
	rec := a.browser(t).do(http.MethodGet, "/auth/login", http.Header{"Accept-Language": {"en"}})
	if want := a.i18n.Locale("en").T("login.error.unavailable"); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("got %d\n%s", rec.Code, rec.Body)
	}
}

func TestSessionExpiresWithoutUse(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()

	// Used two days later: still valid, and renewed for SessionTTL.
	a.clock.Add(48 * time.Hour)
	rec := b.do(http.MethodGet, "/", nil)
	if c := setCookie(rec, "kartenn_session"); rec.Code != http.StatusOK || c == nil || c.MaxAge != int(auth.SessionTTL.Seconds()) {
		t.Fatalf("two days later: %d, cookie %+v; want the page and a renewed cookie", rec.Code, c)
	}
	// So it outlives its first expiry...
	a.clock.Add(auth.SessionTTL - time.Hour)
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusOK {
		t.Fatalf("after the first expiry: %d, want the renewed session", rec.Code)
	}
	// ...but not SessionTTL without use.
	a.clock.Add(auth.SessionTTL + time.Second)
	rec = b.do(http.MethodGet, "/", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expired session: %d to %q, want the login page", rec.Code, rec.Header().Get("Location"))
	}
	if c := setCookie(rec, "kartenn_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("expired session: cookie %+v, want it cleared", c)
	}
}

func TestLogout(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	stolen := *b.cookies["kartenn_session"]

	// Another site cannot log the user out.
	rec := b.do(http.MethodPost, "/auth/logout", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Accept-Language": {"en"}})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Request refused") {
		t.Fatalf("cross-site logout: %d\n%s", rec.Code, rec.Body)
	}
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusOK {
		t.Fatalf("after a cross-site logout: %d, want the session kept", rec.Code)
	}
	// Nor is GET a logout.
	if rec := b.do(http.MethodGet, "/auth/logout", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /auth/logout: %d, want 405", rec.Code)
	}

	rec = b.do(http.MethodPost, "/auth/logout", http.Header{"Sec-Fetch-Site": {"same-origin"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?logged_out" {
		t.Fatalf("logout: %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	// The provider announces no end_session_endpoint: its session stays.
	page := b.do(http.MethodGet, "/login?logged_out", http.Header{"Accept-Language": {"en"}}).Body.String()
	if want := a.i18n.Locale("en").T("login.logged_out", "127.0.0.1"); !strings.Contains(page, want) {
		t.Errorf("logged out page without %q:\n%s", want, page)
	}
	if c := setCookie(rec, "kartenn_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("logout: cookie %+v, want it cleared", c)
	}
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM sessions").Scan(&n); err != nil || n != 0 {
		t.Errorf("sessions after logout = %d (%v), want 0", n, err)
	}
	// The old token is dead, even if a copy of the cookie survived.
	b.cookies["kartenn_session"] = &stolen
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("old token after logout: %d, want a redirection to the login page", rec.Code)
	}
}

func TestLogoutAtTheProvider(t *testing.T) {
	// The end_session_endpoint comes before KARTENN_OIDC_LOGOUT_URL.
	a := newApp(t, appOptions{logout: "https://auth.example.org/logout"})
	a.provider.SetEndSession(true)
	b := a.browser(t)
	b.mustLogin()
	rec := b.do(http.MethodPost, "/auth/logout", nil)
	want := a.provider.URL + "/logout?client_id=kartenn&post_logout_redirect_uri=http%3A%2F%2Flocalhost%3A8080%2Flogin"
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Fatalf("logout: %d to %q, want %q", rec.Code, rec.Header().Get("Location"), want)
	}
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("home after logout: %d, want a redirection to the login page", rec.Code)
	}
}

func TestLogoutAtTheConfiguredURL(t *testing.T) {
	const logout = "https://auth.example.org/logout?rd=http%3A%2F%2Flocalhost%3A8080%2Flogin"
	a := newApp(t, appOptions{logout: logout})
	b := a.browser(t)
	b.mustLogin()
	rec := b.do(http.MethodPost, "/auth/logout", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != logout {
		t.Fatalf("logout: %d to %q, want %q", rec.Code, rec.Header().Get("Location"), logout)
	}
	if c := setCookie(rec, "kartenn_session"); c == nil || c.MaxAge >= 0 {
		t.Errorf("logout: cookie %+v, want it cleared", c)
	}
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM sessions").Scan(&n); err != nil || n != 0 {
		t.Errorf("sessions after logout = %d (%v), want 0", n, err)
	}
}

func TestLogoutAtTheConfiguredURLWhenTheProviderIsDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	const logout = "https://auth.example.org/logout"
	a := newApp(t, appOptions{issuer: down.URL, logout: logout})
	// A session opened before the provider went down.
	users := auth.NewStore(a.db, a.clock.Now)
	user, err := users.UpsertUser(t.Context(), auth.Identity{Issuer: down.URL, Subject: "alice", Name: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := users.CreateSession(t.Context(), user.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	b := a.browser(t)
	b.cookies["kartenn_session"] = &http.Cookie{Name: "kartenn_session", Value: token} //nolint:gosec // G124: only name and value are sent back
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusOK {
		t.Fatalf("home before logout: %d, want 200", rec.Code)
	}
	rec := b.do(http.MethodPost, "/auth/logout", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != logout {
		t.Fatalf("logout: %d to %q, want %q", rec.Code, rec.Header().Get("Location"), logout)
	}
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("home after logout: %d, want a redirection to the login page", rec.Code)
	}
}

func TestConcurrentLoginsBothSucceed(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	first := b.startLogin("/?tab=1")
	second := b.startLogin("/?tab=2") // another tab, before the first comes back
	if n := len(b.loginCookies()); n != 2 {
		t.Fatalf("login cookies = %d, want one per attempt", n)
	}
	for _, tt := range []struct {
		authURL *url.URL
		next    string
	}{{first, "/?tab=1"}, {second, "/?tab=2"}} {
		rec := b.do(http.MethodGet, b.authorize(tt.authURL), nil)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tt.next {
			t.Errorf("callback: %d to %q, want %q\n%s", rec.Code, rec.Header().Get("Location"), tt.next, rec.Body)
		}
	}
	if n := len(b.loginCookies()); n != 0 {
		t.Errorf("login cookies left = %d, want 0", n)
	}
}

func TestPendingLoginsAreBounded(t *testing.T) {
	for _, base := range []string{"http://localhost:8080", "https://kartenn.example.org"} {
		b := newApp(t, appOptions{base: base}).browser(t)
		var last *url.URL
		for range 10 {
			last = b.startLogin("")
			if n := len(b.loginCookies()); n > maxAttempts {
				t.Fatalf("%s: %d login cookies, want at most %d", base, n, maxAttempts)
			}
		}
		if rec := b.do(http.MethodGet, b.authorize(last), nil); rec.Code != http.StatusSeeOther {
			t.Errorf("%s: latest attempt: %d, want a login", base, rec.Code)
		}
	}
}

func TestLoginReplacesThePreviousSession(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	old := *b.cookies["kartenn_session"]
	b.mustLogin()
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM sessions").Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions = %d (%v), want only the new one", n, err)
	}
	b.cookies["kartenn_session"] = &old
	if rec := b.do(http.MethodGet, "/", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("previous session: %d, want it ended", rec.Code)
	}
}

func TestLoggedInPagesAreNotCached(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	if cc := b.do(http.MethodGet, "/login", nil).Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("login page: Cache-Control = %q, want no-cache", cc)
	}
	b.mustLogin()
	if cc := b.do(http.MethodGet, "/", nil).Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("home: Cache-Control = %q, want no-store", cc)
	}
}

func TestSafeNext(t *testing.T) {
	for next, want := range map[string]string{
		"":                                 "/",
		"/":                                "/",
		"/cards/12?tab=history":            "/cards/12?tab=history",
		"/?q=a%2Fb#top":                    "/?q=a%2Fb#top",
		"cards":                            "/",
		"//evil.example/":                  "/",
		"/\\evil.example":                  "/",
		"https://evil.example/":            "/",
		"/%0d%0aSet-Cookie:x":              "/%0d%0aSet-Cookie:x",
		"/a\r\nSet-Cookie: x=1":            "/",
		"/login":                           "/",
		"/login?next=/":                    "/",
		"/auth/callback?code=x":            "/",
		"/" + strings.Repeat("a", maxNext): "/",
	} {
		if got := safeNext(next); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", next, got, want)
		}
	}
}

func TestLoginErrorsUseKnownMessages(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range loginErrors {
		for _, lang := range b.Langs() {
			if !b.Locale(lang).Has(e.key) {
				t.Errorf("%v: key %q is missing from the %s catalog", e.err, e.key, lang)
			}
		}
	}
}
