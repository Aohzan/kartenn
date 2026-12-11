package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/auth"
)

const (
	// loginTTL is how long a login attempt waits for the provider's callback.
	loginTTL = 10 * time.Minute
	// maxNext bounds the length of the page to return to after login.
	maxNext = 1024
	// maxAttempts bounds the pending login cookies, so that the Cookie
	// header stays far below the 8 KB limit of common reverse proxies.
	maxAttempts = 3
)

// loginPage is the Data of templates/login.html.
type loginPage struct {
	// LoginURL starts the login and comes back to the requested page.
	LoginURL string
	// Provider is the host of the issuer, Instance the host of the base URL.
	Provider, Instance string
	// Error is the catalog key of the message of a failed login.
	Error string
	// LoggedOut tells that the user just logged out of Kartenn only: the
	// provider announces no end_session_endpoint and no
	// KARTENN_OIDC_LOGOUT_URL is set.
	LoggedOut bool
}

// loginErrors are the catalog keys and statuses of the failed logins.
var loginErrors = []struct {
	err    error
	key    string
	status int
}{
	{auth.ErrState, "login.error.state", http.StatusBadRequest},
	{auth.ErrDenied, "login.error.denied", http.StatusForbidden},
	{auth.ErrInvalidToken, "login.error.invalid", http.StatusBadRequest},
	{auth.ErrUnavailable, "login.error.unavailable", http.StatusBadGateway},
	{auth.ErrDisabled, "login.error.disabled", http.StatusForbidden},
}

// attempt is the content of the login cookie: the secrets of the flow and
// the page to return to.
type attempt struct {
	auth.Attempt
	Next string `json:"next"`
}

type userKey struct{}

// userFrom returns the logged in user of the request, or nil.
func userFrom(ctx context.Context) *auth.User {
	u, _ := ctx.Value(userKey{}).(*auth.User)
	return u
}

// cookieName prefixes the name with __Host- over https: the browser then
// only accepts the cookie from this host, Secure, for the whole site.
func (s *Server) cookieName(name string) string {
	if s.https() {
		return "__Host-" + name
	}
	return name
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration) {
	// Secure follows the scheme of the base URL: a local http instance works.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: HttpOnly, SameSite set, Secure over https
		Name:     s.cookieName(name),
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		Secure:   s.https(),
		// Lax: the cookies come with the provider's redirection to the
		// callback, a top-level GET, but not with cross-site POSTs.
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -time.Second)
}

func (s *Server) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(s.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

// session returns the session of the request's cookie, sending the cookie
// again when its expiry moved. A missing or dead session is (nil, nil).
func (s *Server) session(w http.ResponseWriter, r *http.Request) (*auth.Session, error) {
	token := s.cookie(r, "kartenn_session")
	if token == "" {
		return nil, nil
	}
	sess, err := s.opts.Users.Authenticate(r.Context(), token)
	if errors.Is(err, auth.ErrNoSession) {
		s.clearCookie(w, "kartenn_session")
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sess.Renewed {
		s.setCookie(w, "kartenn_session", token, auth.SessionTTL)
	}
	return &sess, nil
}

// requireUser serves next to logged in users only, and sends the others to
// the login page, which brings them back afterwards.
func (s *Server) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.session(w, r)
		if err != nil {
			slog.ErrorContext(r.Context(), "session", "error", err)
			s.renderError(w, r, http.StatusInternalServerError)
			return
		}
		if sess == nil {
			target := "/login"
			if back := r.URL.RequestURI(); (r.Method == http.MethodGet || r.Method == http.MethodHead) && back != "/" {
				target += "?next=" + url.QueryEscape(back)
			}
			redirect(w, r, target)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, &sess.User)))
	}
}

// loginForm serves GET /login: the login button, or the requested page for
// a user already logged in.
func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	sess, err := s.session(w, r)
	if err != nil {
		slog.ErrorContext(r.Context(), "session", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if sess != nil {
		redirect(w, r, next)
		return
	}
	s.renderLogin(w, r, http.StatusOK, next, loginPage{LoggedOut: r.URL.Query().Has("logged_out")})
}

// renderLogin renders the login page, with the error or notice of page.
func (s *Server) renderLogin(w http.ResponseWriter, r *http.Request, status int, next string, page loginPage) {
	page.LoginURL = "/auth/login"
	page.Provider = s.opts.OIDC.ProviderName()
	page.Instance = r.Host
	if next != "/" {
		page.LoginURL += "?next=" + url.QueryEscape(next)
	}
	if s.opts.BaseURL != nil {
		page.Instance = s.opts.BaseURL.Host
	}
	s.render(w, r, status, "login", page)
}

// startLogin serves GET /auth/login: it keeps a new attempt in a cookie and
// sends the browser to the provider.
func (s *Server) startLogin(w http.ResponseWriter, r *http.Request) {
	a := attempt{Attempt: auth.NewAttempt(), Next: safeNext(r.URL.Query().Get("next"))}
	authURL, err := s.opts.OIDC.AuthCodeURL(r.Context(), a.Attempt)
	if err != nil {
		s.loginFailed(w, r, a.Next, err)
		return
	}
	value, err := json.Marshal(a)
	if err != nil {
		s.loginFailed(w, r, a.Next, err)
		return
	}
	// One cookie per attempt: logins started in two tabs both succeed. Past
	// maxAttempts pending ones, the older are dropped and fail with ErrState.
	if pending := s.loginCookies(r); len(pending) >= maxAttempts {
		for _, name := range pending {
			s.clearCookie(w, name)
		}
	}
	s.setCookie(w, loginCookie(a.State), base64.RawURLEncoding.EncodeToString(value), loginTTL)
	w.Header().Set("Cache-Control", "no-store")
	// The provider's URL comes from its discovery document, not from the request.
	http.Redirect(w, r, authURL, http.StatusFound)
}

// callback serves GET /auth/callback: it checks the provider's answer
// against the attempt of this browser, saves the user and opens a session.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	var a attempt
	if state := r.URL.Query().Get("state"); isToken(state) {
		if raw, err := base64.RawURLEncoding.DecodeString(s.cookie(r, loginCookie(state))); err == nil {
			_ = json.Unmarshal(raw, &a) // a broken cookie leaves an empty state: ErrState
		}
		s.clearCookie(w, loginCookie(state)) // single use
	}
	next := safeNext(a.Next)

	id, err := s.opts.OIDC.Callback(r.Context(), a.Attempt, r.URL.Query())
	if err != nil {
		s.loginFailed(w, r, next, err)
		return
	}
	user, err := s.opts.Users.UpsertUser(r.Context(), id)
	if err != nil {
		s.loginFailed(w, r, next, err)
		return
	}
	// A new user gets a personal wallet; a later login has it already.
	if err := s.opts.Wallets.EnsurePersonal(r.Context(), user.ID); err != nil {
		s.loginFailed(w, r, next, err)
		return
	}
	// A new login replaces the session this browser may still have.
	if old := s.cookie(r, "kartenn_session"); old != "" {
		if err := s.opts.Users.DeleteSession(r.Context(), old); err != nil {
			s.loginFailed(w, r, next, err)
			return
		}
	}
	token, err := s.opts.Users.CreateSession(r.Context(), user.ID, r.UserAgent())
	if err != nil {
		s.loginFailed(w, r, next, err)
		return
	}
	slog.InfoContext(r.Context(), "login", "user", user.ID)
	s.setCookie(w, "kartenn_session", token, auth.SessionTTL)
	redirect(w, r, next)
}

// loginFailed logs why a login failed and shows the login page with its
// message, or the error page when it is not the login's fault.
func (s *Server) loginFailed(w http.ResponseWriter, r *http.Request, next string, err error) {
	for _, e := range loginErrors {
		if errors.Is(err, e.err) {
			slog.WarnContext(r.Context(), "login failed", "error", err)
			s.renderLogin(w, r, e.status, next, loginPage{Error: e.key})
			return
		}
	}
	slog.ErrorContext(r.Context(), "login failed", "error", err)
	s.renderError(w, r, http.StatusInternalServerError)
}

// logout serves POST /auth/logout. Cross-site POSTs are refused before,
// by the cross-origin protection of every unsafe method.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if token := s.cookie(r, "kartenn_session"); token != "" {
		if err := s.opts.Users.DeleteSession(r.Context(), token); err != nil {
			slog.ErrorContext(r.Context(), "logout", "error", err)
			s.renderError(w, r, http.StatusInternalServerError)
			return
		}
	}
	s.clearCookie(w, "kartenn_session")
	// End the session at the provider too, which then comes back to /login;
	// else tell the user that it stays open there.
	if end := s.opts.OIDC.LogoutURL(r.Context()); end != "" {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, end, http.StatusSeeOther) //nolint:gosec // G710: from the discovery document or the configuration
		return
	}
	redirect(w, r, "/login?logged_out")
}

// loginCookies returns the names, without the __Host- prefix, of the login
// attempt cookies of the request.
func (s *Server) loginCookies(r *http.Request) []string {
	var names []string
	for _, c := range r.Cookies() {
		if name, ok := strings.CutPrefix(c.Name, s.cookieName("")); ok && strings.HasPrefix(name, loginCookie("")) {
			names = append(names, name)
		}
	}
	return names
}

// loginCookie is the name of the cookie of the login attempt of state.
func loginCookie(state string) string {
	return "kartenn_login_" + state
}

// isToken tells whether s looks like a state from auth.NewAttempt: 32
// bytes in 43 base64url characters, also valid in a cookie name.
func isToken(s string) bool {
	b, err := base64.RawURLEncoding.DecodeString(s)
	return len(s) == 43 && err == nil && len(b) == 32
}

// redirect sends the browser to a local page with a GET.
func redirect(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: local paths only, see safeNext
}

// safeNext returns next when it is a page of this site to come back to
// after login, else "/": never another site (open redirection) nor the
// login pages themselves (a loop).
func safeNext(next string) string {
	if len(next) > maxNext || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\x00\r\n\t") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil ||
		u.Path == "/login" || strings.HasPrefix(u.Path, "/auth/") {
		return "/"
	}
	return next
}
