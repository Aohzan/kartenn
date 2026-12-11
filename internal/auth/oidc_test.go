package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/Aohzan/kartenn/internal/auth/authtest"
)

const redirectURL = "http://kartenn.test/auth/callback"

func newOIDC(t *testing.T, issuer, secret string) *OIDC {
	t.Helper()
	o, err := NewOIDC(OIDCConfig{Issuer: issuer, ClientID: authtest.ClientID, ClientSecret: secret, RedirectURL: redirectURL})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// authorize sends the browser to the provider and returns the query of the
// callback it is redirected to.
func authorize(t *testing.T, o *OIDC, a Attempt) url.Values {
	t.Helper()
	authURL, err := o.AuthCodeURL(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, authURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("authorization: %s, Location %q", resp.Status, resp.Header.Get("Location"))
	}
	if got := callback.Scheme + "://" + callback.Host + callback.Path; got != redirectURL {
		t.Fatalf("redirected to %s, want %s", got, redirectURL)
	}
	return callback.Query()
}

func TestCallbackReturnsTheIdentity(t *testing.T) {
	p := authtest.NewProvider(t)
	o := newOIDC(t, p.URL, authtest.ClientSecret)
	if got := o.ProviderName(); got != "127.0.0.1" {
		t.Errorf("ProviderName = %q, want the issuer host", got)
	}
	a := NewAttempt()
	id, err := o.Callback(t.Context(), a, authorize(t, o, a))
	if err != nil {
		t.Fatal(err)
	}
	want := Identity{Issuer: p.URL, Subject: authtest.Subject, Email: authtest.Email, Name: authtest.Name}
	if id != want {
		t.Errorf("identity = %+v, want %+v", id, want)
	}
}

func TestCallbackNameFallsBack(t *testing.T) {
	p := authtest.NewProvider(t)
	o := newOIDC(t, p.URL, authtest.ClientSecret)
	for _, tt := range []struct {
		claims map[string]any
		want   string
	}{
		{map[string]any{"name": "", "preferred_username": "alice"}, "alice"},
		{map[string]any{"name": nil}, authtest.Email},
		{map[string]any{"name": nil, "email": nil}, authtest.Subject},
	} {
		drop := func(c map[string]any) {
			for k, v := range tt.claims {
				c[k] = v
			}
		}
		p.SetClaims(drop)
		p.SetUserInfo(drop)
		a := NewAttempt()
		id, err := o.Callback(t.Context(), a, authorize(t, o, a))
		if err != nil {
			t.Fatal(err)
		}
		if id.Name != tt.want {
			t.Errorf("claims %v: name = %q, want %q", tt.claims, id.Name, tt.want)
		}
	}
}

func TestCallbackTakesTheProfileFromUserInfo(t *testing.T) {
	p := authtest.NewProvider(t)
	o := newOIDC(t, p.URL, authtest.ClientSecret)
	// As Authelia without a claims policy: only sub in the ID token.
	p.SetClaims(func(c map[string]any) {
		delete(c, "email")
		delete(c, "name")
	})
	a := NewAttempt()
	id, err := o.Callback(t.Context(), a, authorize(t, o, a))
	if err != nil {
		t.Fatal(err)
	}
	if id.Email != authtest.Email || id.Name != authtest.Name {
		t.Errorf("identity = %+v, want the email and name of UserInfo", id)
	}

	// The ID token comes first.
	p.SetClaims(func(c map[string]any) { delete(c, "email") })
	p.SetUserInfo(func(c map[string]any) { c["name"] = "Other name" })
	a = NewAttempt()
	if id, err = o.Callback(t.Context(), a, authorize(t, o, a)); err != nil || id.Name != authtest.Name || id.Email != authtest.Email {
		t.Errorf("identity = %+v (%v), want the ID token's name and UserInfo's email", id, err)
	}

	// UserInfo must be about the same user.
	p.SetUserInfo(func(c map[string]any) { c["sub"] = "someone-else" })
	a = NewAttempt()
	if _, err = o.Callback(t.Context(), a, authorize(t, o, a)); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("other UserInfo sub: err = %v, want ErrInvalidToken", err)
	}

	// A complete ID token needs no UserInfo call.
	p.SetClaims(nil)
	a = NewAttempt()
	if _, err = o.Callback(t.Context(), a, authorize(t, o, a)); err != nil {
		t.Errorf("complete ID token: %v", err)
	}
}

func TestLogoutURL(t *testing.T) {
	p := authtest.NewProvider(t)
	o, err := NewOIDC(OIDCConfig{
		Issuer: p.URL, ClientID: authtest.ClientID, ClientSecret: authtest.ClientSecret,
		RedirectURL: redirectURL, PostLogoutRedirectURL: "http://kartenn.test/login",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.LogoutURL(t.Context()); got != "" {
		t.Errorf("no end_session_endpoint: LogoutURL = %q, want none", got)
	}

	p = authtest.NewProvider(t)
	p.SetEndSession(true)
	o.provider.Store(nil)
	o.cfg.Issuer = p.URL
	want := p.URL + "/logout?client_id=kartenn&post_logout_redirect_uri=http%3A%2F%2Fkartenn.test%2Flogin"
	if got := o.LogoutURL(t.Context()); got != want {
		t.Errorf("LogoutURL = %q, want %q", got, want)
	}

	// The end_session_endpoint comes before the fallback.
	o.cfg.FallbackLogoutURL = "https://auth.example.org/logout?rd=x"
	if got := o.LogoutURL(t.Context()); got != want {
		t.Errorf("with a fallback: LogoutURL = %q, want %q", got, want)
	}

	o.cfg.FallbackLogoutURL = ""
	o.cfg.PostLogoutRedirectURL = ""
	if got := o.LogoutURL(t.Context()); got != "" {
		t.Errorf("without a post-logout redirection: LogoutURL = %q, want none", got)
	}
}

func TestLogoutURLFallback(t *testing.T) {
	p := authtest.NewProvider(t)
	const fallback = "https://auth.example.org/logout?rd=https%3A%2F%2Fkartenn.test%2Flogin"
	o, err := NewOIDC(OIDCConfig{
		Issuer: p.URL, ClientID: authtest.ClientID, ClientSecret: authtest.ClientSecret,
		RedirectURL: redirectURL, PostLogoutRedirectURL: "http://kartenn.test/login",
		FallbackLogoutURL: fallback,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.LogoutURL(t.Context()); got != fallback {
		t.Errorf("no end_session_endpoint: LogoutURL = %q, want the fallback %q", got, fallback)
	}

	// Without a post-logout redirection, the end_session_endpoint is skipped.
	p.SetEndSession(true)
	o.provider.Store(nil)
	o.cfg.PostLogoutRedirectURL = ""
	if got := o.LogoutURL(t.Context()); got != fallback {
		t.Errorf("without a post-logout redirection: LogoutURL = %q, want the fallback %q", got, fallback)
	}

	// Nor does a provider that cannot be reached keep the user there.
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	o.provider.Store(nil)
	o.cfg.Issuer = down.URL
	o.cfg.PostLogoutRedirectURL = "http://kartenn.test/login"
	if got := o.LogoutURL(t.Context()); got != fallback {
		t.Errorf("provider down: LogoutURL = %q, want the fallback %q", got, fallback)
	}
}

func TestCallbackErrors(t *testing.T) {
	p := authtest.NewProvider(t)
	for name, tt := range map[string]struct {
		secret string
		claims func(map[string]any)
		query  func(q url.Values, a Attempt) url.Values
		want   error
	}{
		"other state": {query: func(q url.Values, _ Attempt) url.Values {
			q.Set("state", NewAttempt().State)
			return q
		}, want: ErrState},
		"no state": {query: func(q url.Values, _ Attempt) url.Values {
			q.Del("state")
			return q
		}, want: ErrState},
		"provider error": {query: func(_ url.Values, a Attempt) url.Values {
			return url.Values{"state": {a.State}, "error": {"access_denied"}}
		}, want: ErrDenied},
		"no code": {query: func(q url.Values, _ Attempt) url.Values {
			q.Del("code")
			return q
		}, want: ErrDenied},
		// The code is used once more by the test, below.
		"replayed code":       {want: ErrUnavailable},
		"wrong client secret": {secret: "wrong", want: ErrUnavailable},
		"other nonce":         {claims: func(c map[string]any) { c["nonce"] = "other" }, want: ErrInvalidToken},
		"expired token": {claims: func(c map[string]any) {
			c["exp"] = time.Now().Add(-time.Minute).Unix()
		}, want: ErrInvalidToken},
		"other audience": {claims: func(c map[string]any) { c["aud"] = "other-client" }, want: ErrInvalidToken},
		"other issuer":   {claims: func(c map[string]any) { c["iss"] = "https://evil.example" }, want: ErrInvalidToken},
		"no subject":     {claims: func(c map[string]any) { delete(c, "sub") }, want: ErrInvalidToken},
	} {
		t.Run(name, func(t *testing.T) {
			secret := tt.secret
			if secret == "" {
				secret = authtest.ClientSecret
			}
			o := newOIDC(t, p.URL, secret)
			p.SetClaims(tt.claims)
			a := NewAttempt()
			q := authorize(t, o, a)
			if name == "replayed code" {
				if _, err := o.Callback(t.Context(), a, q); err != nil {
					t.Fatalf("first use of the code: %v", err)
				}
			}
			if tt.query != nil {
				q = tt.query(q, a)
			}
			_, err := o.Callback(t.Context(), a, q)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			var expired *oidc.TokenExpiredError
			if (name == "expired token") != errors.As(err, &expired) {
				t.Errorf("err = %v: TokenExpiredError only for the expired token", err)
			}
		})
	}
}

func TestDiscoveryIsRetriedUntilItWorks(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer down.Close()
	o := newOIDC(t, down.URL, authtest.ClientSecret)
	if _, err := o.AuthCodeURL(t.Context(), NewAttempt()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("provider down: err = %v, want ErrUnavailable", err)
	}
	if o.provider.Load() != nil {
		t.Fatal("a failed discovery must not be kept")
	}

	// The provider is back (here, at another address).
	o.cfg.Issuer = authtest.NewProvider(t).URL
	if _, err := o.AuthCodeURL(t.Context(), NewAttempt()); err != nil {
		t.Fatalf("provider up: %v", err)
	}
	if o.provider.Load() == nil {
		t.Fatal("a successful discovery must be kept")
	}
}
