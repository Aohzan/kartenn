package web

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/auth"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// newTestServer returns the handler of a server with a fresh database and
// an OIDC client that is never called: see newApp to log in.
func newTestServer(t *testing.T, opts Options) http.Handler {
	t.Helper()
	return newServer(t, opts).Handler()
}

func newServer(t *testing.T, opts Options) *Server {
	t.Helper()
	if opts.I18n == nil {
		b, err := i18n.Load()
		if err != nil {
			t.Fatal(err)
		}
		opts.I18n = b
	}
	if opts.Version == "" {
		opts.Version = "test"
	}
	if opts.Users == nil || opts.Wallets == nil || opts.Cards == nil || opts.Catalog == nil || opts.APIKeys == nil {
		database := newDB(t)
		opts.Users = auth.NewStore(database, nil)
		opts.Wallets = wallet.NewStore(database, nil)
		opts.Cards = card.NewStore(database, nil, nil)
		opts.Catalog = catalog.NewStore(database, nil)
		opts.APIKeys = apikey.NewStore(database, nil)
	}
	if opts.OIDC == nil {
		o, err := auth.NewOIDC(auth.OIDCConfig{
			Issuer: "http://127.0.0.1:1", ClientID: "kartenn", ClientSecret: "secret",
			RedirectURL: "http://localhost:8080/auth/callback",
		})
		if err != nil {
			t.Fatal(err)
		}
		opts.OIDC = o
	}
	s, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func get(t *testing.T, h http.Handler, target string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type pinger struct{ err error }

func (p pinger) PingContext(context.Context) error { return p.err }

func TestHealthz(t *testing.T) {
	for name, tt := range map[string]struct {
		db     Pinger
		status int
		body   string
	}{
		"no database":     {nil, http.StatusOK, "ok\n"},
		"database up":     {pinger{}, http.StatusOK, "ok\n"},
		"database broken": {pinger{errors.New("disk I/O error")}, http.StatusServiceUnavailable, "database unavailable\n"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := get(t, newTestServer(t, Options{DB: tt.db}), "/healthz", nil)
			if rec.Code != tt.status || rec.Body.String() != tt.body {
				t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body, tt.status, tt.body)
			}
		})
	}
}

func TestFooterLinksTheVersion(t *testing.T) {
	for version, want := range map[string]string{
		"0.9.0":  `<a class="footer-version" href="https://github.com/Aohzan/kartenn/releases/tag/v0.9.0">Kartenn v0.9.0</a>`,
		"v1.2.3": `<a class="footer-version" href="https://github.com/Aohzan/kartenn/releases/tag/v1.2.3">Kartenn v1.2.3</a>`,
		"dev":    `<a class="footer-version" href="https://github.com/Aohzan/kartenn">Kartenn dev</a>`,
		"pr-12":  `<a class="footer-version" href="https://github.com/Aohzan/kartenn">Kartenn pr-12</a>`,
	} {
		body := get(t, newTestServer(t, Options{Version: version}), "/login", nil).Body.String()
		if !strings.Contains(body, want) {
			t.Errorf("version %q: footer without %s:\n%s", version, want, body)
		}
		if strings.Contains(body, "/auth/logout") {
			t.Errorf("version %q: logout form on a public page", version)
		}
	}
}

func TestWrongMethodGetsTheTranslatedPage(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/healthz", nil)
	req.Header.Set("Accept-Language", "en")
	newTestServer(t, Options{}).ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
		t.Errorf("Allow = %q, want GET", allow)
	}
	if body := rec.Body.String(); !strings.Contains(body, "Action not allowed") {
		t.Errorf("body is not the translated page:\n%s", body)
	}
}

func TestHomeIsTranslated(t *testing.T) {
	b := newApp(t, appOptions{version: "1.2.3"}).browser(t)
	b.mustLogin()
	for _, tt := range []struct {
		acceptLanguage, lang, title string
	}{
		{"", "fr", "Bonjour, Alice"},
		{"en-US,en;q=0.9", "en", "Hello, Alice"},
		{"de", "fr", "Bonjour, Alice"},
	} {
		rec := b.do(http.MethodGet, "/", http.Header{"Accept-Language": {tt.acceptLanguage}})
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: status = %d", tt.acceptLanguage, rec.Code)
		}
		if !strings.Contains(body, `<html lang="`+tt.lang+`">`) || !strings.Contains(body, tt.title) {
			t.Errorf("%q: want lang %s and %q in\n%s", tt.acceptLanguage, tt.lang, tt.title, body)
		}
		if got := rec.Header().Get("Content-Language"); got != tt.lang {
			t.Errorf("%q: Content-Language = %q", tt.acceptLanguage, got)
		}
		if !strings.Contains(rec.Header().Get("Vary"), "Accept-Language") {
			t.Errorf("%q: Vary = %q", tt.acceptLanguage, rec.Header().Get("Vary"))
		}
		if !strings.Contains(body, "1.2.3") {
			t.Errorf("%q: the version is missing", tt.acceptLanguage)
		}
	}
}

func TestPagesHaveNoInlineScriptOrStyle(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	pages := map[string]string{
		"/login":   b.do(http.MethodGet, "/login", nil).Body.String(),
		"/nope":    b.do(http.MethodGet, "/nope", nil).Body.String(),
		"/offline": b.do(http.MethodGet, "/offline", nil).Body.String(),
	}
	b.mustLogin()
	pages["/"] = b.do(http.MethodGet, "/", nil).Body.String()
	pages["/settings"] = b.do(http.MethodGet, "/settings", nil).Body.String()
	for target, body := range pages {
		for _, bad := range []string{"<script>", "<style", " style=", " onclick=", " onload="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q, which the CSP blocks", target, bad)
			}
		}
	}
}

func TestUnknownPathGetsTheTranslatedPage(t *testing.T) {
	h := newTestServer(t, Options{})
	for lang, text := range map[string]string{"fr": "Page introuvable", "en": "Page not found"} {
		rec := get(t, h, "/nope", http.Header{"Accept-Language": {lang}})
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", lang, rec.Code)
		}
		if body := rec.Body.String(); !strings.Contains(body, text) || !strings.Contains(body, `<html lang="`+lang+`">`) {
			t.Errorf("%s: body is not the translated page:\n%s", lang, body)
		}
	}
}

func TestTemplateErrorGetsTheTranslatedPage(t *testing.T) {
	s := newServer(t, Options{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	s.render(rec, req, http.StatusOK, "no-such-page", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "Erreur du serveur") {
		t.Errorf("body is not the translated page:\n%s", body)
	}
}

func TestErrorPagesUseKnownMessages(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for status, page := range errorPages {
		if page.Status != status {
			t.Errorf("errorPages[%d] has status %d", status, page.Status)
		}
		for _, lang := range b.Langs() {
			for _, key := range []string{page.Title, page.Text} {
				if !b.Locale(lang).Has(key) {
					t.Errorf("%d: key %q is missing from the %s catalog", status, key, lang)
				}
			}
		}
	}
}

func TestPagesHaveTheirOwnTitle(t *testing.T) {
	b := newApp(t, appOptions{}).browser(t)
	en := http.Header{"Accept-Language": {"en"}}
	login := b.do(http.MethodGet, "/login", en).Body.String()
	if !strings.Contains(login, "<title>Log in · Kartenn</title>") {
		t.Errorf("login title missing:\n%s", login)
	}
	b.mustLogin()
	home := b.do(http.MethodGet, "/", en).Body.String()
	if !strings.Contains(home, "<title>Kartenn · Shared gift cards and vouchers</title>") {
		t.Errorf("home title missing:\n%s", home)
	}
	missing := b.do(http.MethodGet, "/nope", en).Body.String()
	if !strings.Contains(missing, "<title>Page not found · Kartenn</title>") {
		t.Errorf("404 title missing:\n%s", missing)
	}
}

func TestSecurityHeaders(t *testing.T) {
	for _, tt := range []struct {
		base string
		hsts bool
	}{
		{"http://localhost:8080", false},
		{"https://cartes.example.org", true},
	} {
		u, _ := url.Parse(tt.base)
		h := newTestServer(t, Options{BaseURL: u})
		for _, target := range []string{"/", "/login", "/healthz", "/nope"} {
			rec := get(t, h, target, nil)
			csp := rec.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "data:") {
				t.Errorf("%s %s: CSP = %q", tt.base, target, csp)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
				rec.Header().Get("X-Frame-Options") != "DENY" ||
				rec.Header().Get("Referrer-Policy") == "" {
				t.Errorf("%s %s: headers = %v", tt.base, target, rec.Header())
			}
			if got := rec.Header().Get("Strict-Transport-Security") != ""; got != tt.hsts {
				t.Errorf("%s %s: HSTS sent = %v, want %v", tt.base, target, got, tt.hsts)
			}
		}
	}
}

var staticURL = regexp.MustCompile(`/static/[0-9a-f]{12}/[a-z0-9/._-]+`)

func TestStaticFilesAreVersionedAndCached(t *testing.T) {
	h := newTestServer(t, Options{})
	page := get(t, h, "/login", nil).Body.String()
	urls := staticURL.FindAllString(page, -1)
	if len(urls) < 3 {
		t.Fatalf("static URLs in the page: %v", urls)
	}
	wantTypes := map[string]string{
		".css":   "text/css; charset=utf-8",
		".woff2": "font/woff2",
		".svg":   "image/svg+xml",
	}
	for _, u := range urls {
		rec := get(t, h, u, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d", u, rec.Code)
			continue
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s: Cache-Control = %q", u, cc)
		}
		for ext, ct := range wantTypes {
			if strings.HasSuffix(u, ext) && rec.Header().Get("Content-Type") != ct {
				t.Errorf("%s: Content-Type = %q, want %q", u, rec.Header().Get("Content-Type"), ct)
			}
		}
	}

	css := urls[0]
	for _, u := range urls {
		if strings.HasSuffix(u, ".css") {
			css = u
		}
	}
	// The stylesheet's fonts are relative URLs under the same version.
	sheet := get(t, h, css, nil).Body.String()
	fonts := regexp.MustCompile(`url\("\.\./(fonts/[a-z-]+\.woff2)"\)`).FindAllStringSubmatch(sheet, -1)
	if len(fonts) != 3 {
		t.Errorf("fonts of the stylesheet: %v, want 3", fonts)
	}
	for _, font := range fonts {
		fontURL := css[:strings.Index(css, "/css/")] + "/" + font[1]
		if rec := get(t, h, fontURL, nil); rec.Code != http.StatusOK {
			t.Errorf("font %s: status = %d", fontURL, rec.Code)
		}
	}

	version := strings.Split(css, "/")[2]
	for _, bad := range []string{
		strings.Replace(css, version, "000000000000", 1), // another version
		"/static/" + version + "/css",                    // a folder
		"/static/" + version + "/css/missing.css",
	} {
		if rec := get(t, h, bad, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", bad, rec.Code)
		}
	}
}

func TestAssetVersionChangesWithContent(t *testing.T) {
	a1, err := newAssets(fsOf(map[string]string{"a.css": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	a2, err := newAssets(fsOf(map[string]string{"a.css": "y"}))
	if err != nil {
		t.Fatal(err)
	}
	if a1.version == a2.version {
		t.Error("two different trees have the same version")
	}
	if _, err := a1.url("missing.css"); err == nil {
		t.Error("url of a missing file: want an error")
	}
}

// TestTemplatesUseKnownMessages checks that every key a template translates
// exists in every catalog.
func TestTemplatesUseKnownMessages(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	key := regexp.MustCompile(`\.L\.([TN])\s+"([^"]+)"`)
	files, err := fs.Glob(embedded, "templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v %v", files, err)
	}
	for _, file := range files {
		src, err := fs.ReadFile(embedded, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range key.FindAllStringSubmatch(string(src), -1) {
			keys := []string{m[2]}
			if m[1] == "N" { // plural: one key per form
				keys = []string{m[2] + ".one", m[2] + ".other"}
			}
			for _, k := range keys {
				for _, lang := range b.Langs() {
					if !b.Locale(lang).Has(k) {
						t.Errorf("%s: key %q is missing from the %s catalog", file, k, lang)
					}
				}
			}
		}
	}
}

func fsOf(files map[string]string) fs.FS {
	m := fstest.MapFS{}
	for name, content := range files {
		m[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return m
}
