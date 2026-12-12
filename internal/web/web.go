// Package web serves the pages, the static files and the health endpoint of
// Kartenn.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/auth"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/notify"
	"github.com/Aohzan/kartenn/internal/wallet"
)

//go:embed templates static
var embedded embed.FS

// Pinger is the part of *sql.DB that /healthz checks.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Options configure the Server. I18n, Users, Wallets, Cards, Catalog,
// APIKeys and OIDC are required.
type Options struct {
	Version string
	BaseURL *url.URL
	I18n    *i18n.Bundle
	// DB, when set, must answer for /healthz to report ok.
	DB Pinger
	// Users keeps the users and their sessions.
	Users *auth.Store
	// Wallets keeps the wallets and their members.
	Wallets *wallet.Store
	// Cards keeps the cards.
	Cards *card.Store
	// Catalog keeps the brands, the providers and their offers.
	Catalog *catalog.Store
	// APIKeys keeps the API keys of the users and the log of their calls.
	APIKeys *apikey.Store
	// MCP, when set, serves /mcp and the paths under it: the MCP server.
	MCP http.Handler
	// OIDC logs the users in.
	OIDC *auth.OIDC
	// Push sends the notifications, nil when KARTENN_ENCRYPTION_KEY is not
	// set: devices cannot subscribe then.
	Push *notify.Push
	// TimeZone is the time zone of the dates shown, UTC when nil.
	TimeZone *time.Location
	// Now is the clock, time.Now when nil.
	Now func() time.Time
}

// Server holds the parsed templates and the static files.
type Server struct {
	opts    Options
	version version
	// languages are the catalogs, each named in its own language.
	languages []language
	assets    *assets
	pages     map[string]*template.Template
	// sw is the script of the service worker, /sw.js.
	sw []byte
	// pushTests limits the test notifications of each user.
	pushTests *limiter
}

// pageData is what every page template receives.
type pageData struct {
	// L translates: {{.L.T "key"}}.
	L       *i18n.Locale
	Version version
	// User is the logged in user, nil on public pages.
	User *auth.User
	// Page is the name of the page's template, for the navigation.
	Page string
	// Path is the page to come back to after a change of language, empty
	// for a page answering a form.
	Path string
	// Languages are the choices of the language switch.
	Languages []language
	// Language is the language chosen, empty when the page follows the
	// browser.
	Language string
	// Data is the page's own content.
	Data any
}

// repository is the source of Kartenn, linked from the footer.
const repository = "https://github.com/Aohzan/kartenn"

// release matches the version of a release, as semantic-release tags it
// with or without its "v".
var release = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

// version is the version of the footer and the page it links to.
type version struct {
	Label, URL string
}

// newVersion links a release to the page of its tag, any other build
// ("dev") to the repository.
func newVersion(v string) version {
	if release.MatchString(v) {
		label := "v" + strings.TrimPrefix(v, "v")
		return version{label, repository + "/releases/tag/" + label}
	}
	return version{v, repository}
}

// errorPage is the Data of templates/error.html: catalog keys of its texts.
type errorPage struct {
	Status      int
	Title, Text string
}

// errorPages are the error statuses with a translated page.
var errorPages = map[int]errorPage{
	http.StatusForbidden:           {http.StatusForbidden, "error.forbidden.title", "error.forbidden.text"},
	http.StatusNotFound:            {http.StatusNotFound, "error.not_found.title", "error.not_found.text"},
	http.StatusMethodNotAllowed:    {http.StatusMethodNotAllowed, "error.method.title", "error.method.text"},
	http.StatusInternalServerError: {http.StatusInternalServerError, "error.internal.title", "error.internal.text"},
}

// New parses the embedded templates and indexes the static files.
func New(opts Options) (*Server, error) {
	if opts.I18n == nil || opts.Users == nil || opts.Wallets == nil || opts.Cards == nil || opts.Catalog == nil ||
		opts.APIKeys == nil || opts.OIDC == nil {
		return nil, errors.New("web: the i18n bundle, the user, wallet, card, catalog and API key stores and the OIDC client are required")
	}
	static, err := fs.Sub(embedded, "static")
	if err != nil {
		return nil, err
	}
	if opts.TimeZone == nil {
		opts.TimeZone = time.UTC
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Server{opts: opts, version: newVersion(opts.Version), pushTests: newLimiter(pushTestsPerHour, time.Hour, opts.Now)}
	for _, tag := range opts.I18n.Langs() {
		s.languages = append(s.languages, language{Tag: tag, Name: opts.I18n.Locale(tag).T("language.name")})
	}
	if s.assets, err = newAssets(static); err != nil {
		return nil, err
	}
	funcs := template.FuncMap{
		"asset": s.assets.url,
		// local moves a time to the instance's time zone: {{.L.Date (local .T)}}.
		"local": func(t time.Time) time.Time { return t.In(s.opts.TimeZone) },
		// group splits a card number in groups of 4 characters.
		"group": groupCode,
		// neg negates an amount: {{.L.Money (neg .Amount)}}.
		"neg": func(n int64) int64 { return -n },
		// brand is the class of an element in the color of a brand:
		// {{brand .BrandID}}.
		"brand": brandClass,
		// logo is the URL of a brand's logo: {{logo .ID .LogoHash}}.
		"logo": logoURL,
		// monogram stands for a brand without a logo.
		"monogram": monogram,
		// args passes several values to a template: {{template "x" (args
		// "L" $.L "Offer" .)}}.
		"args": templateArgs,
	}
	if s.pages, err = parsePages(embedded, funcs); err != nil {
		return nil, err
	}
	digest, err := s.offlineDigest()
	if err != nil {
		return nil, err
	}
	if s.sw, err = newServiceWorker(s.assets, opts.Version, digest, s.vapidKey()); err != nil {
		return nil, err
	}
	return s, nil
}

// templateArgs makes a map of its arguments, keys and values in turn.
func templateArgs(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, errors.New("args: odd number of arguments")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		key, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("args: key %v is not a string", kv[i])
		}
		m[key] = kv[i+1]
	}
	return m, nil
}

// parsePages parses templates/layout.html with each other template of the
// folder: a page defines the "title" and "main" blocks of the layout.
func parsePages(fsys fs.FS, funcs template.FuncMap) (map[string]*template.Template, error) {
	layout, err := template.New("layout.html").Funcs(funcs).ParseFS(fsys, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(fsys, "templates/*.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{}
	for _, file := range files {
		name := strings.TrimSuffix(path.Base(file), ".html")
		if name == "layout" {
			continue
		}
		clone, err := layout.Clone()
		if err != nil {
			return nil, err
		}
		if pages[name], err = clone.ParseFS(fsys, file); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

// Handler returns the routes of the application, behind the security
// headers and the cross-origin protection of the unsafe methods.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /static/{version}/{path...}", s.assets.serve)
	mux.HandleFunc("GET /manifest.webmanifest", s.manifest)
	mux.HandleFunc("GET /sw.js", s.serviceWorker)
	mux.HandleFunc("GET "+offlinePath, s.offline)
	mux.HandleFunc("GET /offline/cards", s.requireSession(s.offlineCards))
	mux.HandleFunc("GET /settings", s.requireUser(s.settings))
	mux.HandleFunc("POST /settings/reminders", s.requireUser(s.setReminders))
	mux.HandleFunc("GET /settings/api-keys", s.requireUser(s.apiKeys))
	mux.HandleFunc("POST /settings/api-keys", s.requireUser(s.createAPIKey))
	mux.HandleFunc("POST /settings/api-keys/{id}/revoke", s.requireUser(s.revokeAPIKey))
	mux.HandleFunc("POST /push/subscriptions", s.requireSession(s.subscribePush))
	mux.HandleFunc("POST /push/subscriptions/delete", s.requireSession(s.unsubscribePush))
	mux.HandleFunc("POST /push/test", s.requireSession(s.testPush))
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("GET /auth/login", s.startLogin)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/logout", s.logout)
	mux.HandleFunc("POST /language", s.setLanguage)
	mux.HandleFunc("GET /{$}", s.requireUser(s.home))
	mux.HandleFunc("GET /wallets", s.requireUser(s.wallets))
	mux.HandleFunc("POST /wallets", s.requireUser(s.createWallet))
	mux.HandleFunc("GET /wallets/new", s.requireUser(s.newWallet))
	mux.HandleFunc("GET /wallets/{id}", s.requireUser(s.wallet))
	mux.HandleFunc("GET /wallets/{id}/leave", s.requireUser(s.confirmLeave))
	mux.HandleFunc("POST /wallets/{id}/leave", s.requireUser(s.leaveWallet))
	mux.HandleFunc("GET /wallets/{id}/delete", s.requireUser(s.confirmDelete))
	mux.HandleFunc("POST /wallets/{id}/delete", s.requireUser(s.deleteWallet))
	mux.HandleFunc("POST /wallets/{id}/invites", s.requireUser(s.createInvite))
	mux.HandleFunc("POST /wallets/{id}/invites/{invite}/revoke", s.requireUser(s.revokeInvite))
	mux.HandleFunc("POST /wallets/{id}/members/{member}/promote", s.requireUser(s.promoteMember))
	mux.HandleFunc("POST /wallets/{id}/members/{member}/demote", s.requireUser(s.demoteMember))
	mux.HandleFunc("POST /wallets/{id}/members/{member}/remove", s.requireUser(s.removeMember))
	mux.HandleFunc("GET /cards/new", s.requireUser(s.newCard))
	mux.HandleFunc("POST /cards", s.requireUser(s.createCard))
	mux.HandleFunc("GET /cards/{id}", s.requireUser(s.card))
	mux.HandleFunc("POST /cards/{id}", s.requireUser(s.updateCard))
	mux.HandleFunc("GET /cards/{id}/edit", s.requireUser(s.editCard))
	mux.HandleFunc("POST /cards/{id}/archive", s.requireUser(s.archiveCard))
	mux.HandleFunc("POST /cards/{id}/unarchive", s.requireUser(s.unarchiveCard))
	mux.HandleFunc("GET /cards/{id}/delete", s.requireUser(s.confirmDeleteCard))
	mux.HandleFunc("POST /cards/{id}/delete", s.requireUser(s.deleteCard))
	mux.HandleFunc("GET /cards/{id}/spend", s.requireUser(s.spendForm))
	mux.HandleFunc("POST /cards/{id}/transactions", s.requireUser(s.spend))
	mux.HandleFunc("POST /cards/{id}/transactions/{transaction}/delete", s.requireUser(s.deleteTransaction))
	mux.HandleFunc("POST /cards/{id}/use", s.requireUser(s.useVoucher))
	mux.HandleFunc("POST /cards/{id}/unuse", s.requireUser(s.unuseVoucher))
	mux.HandleFunc("GET /cards/{id}/checkout", s.checkout)
	mux.HandleFunc("GET /cards/{id}/barcode", s.requireUser(s.barcode))
	mux.HandleFunc("POST /cards/{id}/attachments", s.requireUser(s.attach))
	mux.HandleFunc("GET /cards/{id}/attachments/{attachment}", s.requireUser(s.attachment))
	mux.HandleFunc("POST /cards/{id}/attachments/{attachment}/delete", s.requireUser(s.deleteAttachment))
	mux.HandleFunc("GET /brands.css", s.requireUser(s.brandStyles))
	mux.HandleFunc("GET /brands", s.requireUser(s.brands))
	mux.HandleFunc("POST /brands", s.requireUser(s.createBrand))
	mux.HandleFunc("GET /brands/new", s.requireUser(s.newBrand))
	mux.HandleFunc("GET /brands/{id}", s.requireUser(s.brand))
	mux.HandleFunc("POST /brands/{id}", s.requireUser(s.updateBrand))
	mux.HandleFunc("GET /brands/{id}/edit", s.requireUser(s.editBrand))
	mux.HandleFunc("POST /brands/{id}/delete", s.requireUser(s.deleteBrand))
	mux.HandleFunc("GET /brands/{id}/logo", s.requireUser(s.logo))
	mux.HandleFunc("POST /brands/{id}/logo", s.requireUser(s.setLogo))
	mux.HandleFunc("GET /brands/{id}/logo/delete", s.requireUser(s.confirmDeleteLogo))
	mux.HandleFunc("POST /brands/{id}/logo/delete", s.requireUser(s.deleteLogo))
	mux.HandleFunc("GET /providers", s.requireUser(s.providers))
	mux.HandleFunc("POST /providers", s.requireUser(s.createProvider))
	mux.HandleFunc("GET /providers/new", s.requireUser(s.newProvider))
	mux.HandleFunc("GET /providers/{id}", s.requireUser(s.provider))
	mux.HandleFunc("POST /providers/{id}", s.requireUser(s.updateProvider))
	mux.HandleFunc("GET /providers/{id}/edit", s.requireUser(s.editProvider))
	mux.HandleFunc("POST /providers/{id}/delete", s.requireUser(s.deleteProvider))
	mux.HandleFunc("POST /offers", s.requireUser(s.createOffer))
	mux.HandleFunc("GET /offers/new", s.requireUser(s.newOffer))
	mux.HandleFunc("POST /offers/{id}", s.requireUser(s.updateOffer))
	mux.HandleFunc("GET /offers/{id}/edit", s.requireUser(s.editOffer))
	mux.HandleFunc("GET /offers/{id}/delete", s.requireUser(s.confirmDeleteOffer))
	mux.HandleFunc("POST /offers/{id}/delete", s.requireUser(s.deleteOffer))
	mux.HandleFunc("GET /invites/{token}", s.requireUser(s.invite))
	mux.HandleFunc("POST /invites/{token}", s.requireUser(s.joinWallet))
	if s.opts.MCP != nil {
		// Behind API keys, not sessions: the cross-origin protection
		// below still refuses the requests of other sites' pages.
		mux.Handle("/mcp", s.opts.MCP)
		mux.Handle("/mcp/", s.opts.MCP)
	}

	// CSRF: browsers tell cross-site requests apart with Sec-Fetch-Site (or
	// Origin), so forms need no token; the session cookie is SameSite=Lax too.
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, http.StatusForbidden)
	}))
	return securityHeaders(s.https(), csrf.Handler(s.withErrorPages(mux)))
}

// now is the time of the clock.
func (s *Server) now() time.Time { return s.opts.Now() }

// https tells whether the instance is served over https.
func (s *Server) https() bool {
	return s.opts.BaseURL != nil && s.opts.BaseURL.Scheme == "https"
}

// withErrorPages serves the mux, with the translated error page where it
// has no route for the path (404) or for the method (405). A catch-all
// route would answer 404 instead of 405 to a wrong method.
func (s *Server) withErrorPages(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallback, pattern := mux.Handler(r)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{header: http.Header{}}
		fallback.ServeHTTP(rec, r)
		if allow := rec.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		s.renderError(w, r, rec.status)
	})
}

// statusRecorder keeps the status and headers of the mux's own error
// handlers, and drops their plain text body.
type statusRecorder struct {
	header http.Header
	status int
}

func (rec *statusRecorder) Header() http.Header { return rec.header }

func (rec *statusRecorder) Write(b []byte) (int, error) {
	rec.WriteHeader(http.StatusOK)
	return len(b), nil
}

func (rec *statusRecorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
}

// renderError renders the error page of status, or of 404 for a status
// without one.
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int) {
	page, ok := errorPages[status]
	if !ok {
		page = errorPages[http.StatusNotFound]
	}
	s.renderErrorPage(w, r, page)
}

// renderErrorPage renders the error page with its own status and texts.
func (s *Server) renderErrorPage(w http.ResponseWriter, r *http.Request, page errorPage) {
	s.render(w, r, page.Status, "error", page)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.opts.DB != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.opts.DB.PingContext(ctx); err != nil {
			slog.ErrorContext(ctx, "healthz: database unavailable", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "database unavailable\n")
			return
		}
	}
	_, _ = io.WriteString(w, "ok\n")
}

// localeKey holds the language setting of the session's user on a public
// page, which shows nothing else of theirs: the offline page.
type localeKey struct{}

// locale picks the language of the request: the one chosen
// (languageSetting), else the browser's.
func (s *Server) locale(r *http.Request) *i18n.Locale {
	return s.opts.I18n.Match(s.languageSetting(r), r.Header.Get("Accept-Language"))
}

// render executes a page into a buffer first, so that a template error
// gives a clean, translated 500 instead of half a page.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	l := s.locale(r)
	user := userFrom(r.Context())
	chosen := s.languageSetting(r)
	var back string
	if r.Method == http.MethodGet {
		back = r.URL.RequestURI()
	}
	buf, err := s.execute(page, pageData{L: l, Version: s.version, User: user, Page: page, Path: back, Languages: s.languages, Language: chosen, Data: data})
	if err != nil {
		slog.ErrorContext(r.Context(), "render", "page", page, "error", err)
		status = http.StatusInternalServerError
		if buf, err = s.execute("error", pageData{L: l, Version: s.version, User: user, Page: "error", Path: back, Languages: s.languages, Language: chosen, Data: errorPages[status]}); err != nil {
			slog.ErrorContext(r.Context(), "render", "page", "error", "error", err)
			http.Error(w, http.StatusText(status), status)
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", l.Lang())
	if user != nil {
		// Pages of a logged in user stay out of every cache.
		h.Set("Cache-Control", "no-store")
	} else if _, ok := r.Context().Value(localeKey{}).(string); ok {
		// A public page in the session user's language, which may renew
		// the session cookie: never in a shared cache.
		h.Set("Cache-Control", "private, no-cache")
		h.Add("Vary", "Cookie")
	} else {
		h.Set("Cache-Control", "no-cache")
		// The language chosen in the footer, without session.
		h.Add("Vary", "Cookie")
	}
	h.Add("Vary", "Accept-Language")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w) // only fails when the client is gone
}

func (s *Server) execute(page string, data pageData) (*bytes.Buffer, error) {
	t, ok := s.pages[page]
	if !ok {
		return nil, fmt.Errorf("no page %q", page)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		return nil, err
	}
	return &buf, nil
}
