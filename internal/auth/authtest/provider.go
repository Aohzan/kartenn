// Package authtest serves a fake OpenID Connect provider for the tests:
// discovery, signing keys, an authorization endpoint that logs the user in
// at once, a token endpoint that checks client_secret_basic and PKCE, and a
// UserInfo endpoint.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"
)

const keyID = "test-key"

// Default user and client of a Provider.
const (
	ClientID     = "kartenn"
	ClientSecret = "test-secret" //nolint:gosec // G101: a test value
	Subject      = "user-1"
	Email        = "alice@example.org"
	Name         = "Alice"
)

// Provider is a running fake provider. Its URL is the issuer.
type Provider struct {
	*httptest.Server

	key *rsa.PrivateKey

	mu         sync.Mutex
	grants     map[string]grant
	tokens     map[string]bool // access tokens issued
	now        func() time.Time
	claims     func(map[string]any)
	userInfo   func(map[string]any)
	endSession bool
}

// grant is what an authorization code stands for.
type grant struct {
	redirectURI, challenge, nonce string
}

// NewProvider starts a provider, closed at the end of the test.
func NewProvider(t testing.TB) *Provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &Provider{key: key, grants: map[string]grant{}, tokens: map[string]bool{}, now: time.Now}
	keys := &oidctest.Server{
		PublicKeys: []oidctest.PublicKey{{PublicKey: key.Public(), KeyID: keyID, Algorithm: oidc.RS256}},
	}
	mux := http.NewServeMux()
	mux.Handle("/", keys) // /keys
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /auth", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", p.serveUserInfo)
	p.Server = httptest.NewServer(mux)
	keys.SetIssuer(p.URL)
	t.Cleanup(p.Close)
	return p
}

// SetNow sets the clock of the ID tokens' iat and exp.
func (p *Provider) SetNow(now func() time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.now = now
}

// SetClaims lets f change the claims of the next ID tokens, such as their
// nonce, exp, name or email.
func (p *Provider) SetClaims(f func(claims map[string]any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.claims = f
}

// SetUserInfo lets f change the claims of the UserInfo endpoint: sub,
// email and name by default.
func (p *Provider) SetUserInfo(f func(claims map[string]any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.userInfo = f
}

// SetEndSession makes the discovery document announce an
// end_session_endpoint, /logout, which serves nothing.
func (p *Provider) SetEndSession(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endSession = on
}

func (p *Provider) discovery(w http.ResponseWriter, _ *http.Request) {
	doc := map[string]any{
		"issuer":                                p.URL,
		"authorization_endpoint":                p.URL + "/auth",
		"token_endpoint":                        p.URL + "/token",
		"jwks_uri":                              p.URL + "/keys",
		"userinfo_endpoint":                     p.URL + "/userinfo",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{oidc.RS256},
	}
	p.mu.Lock()
	if p.endSession {
		doc["end_session_endpoint"] = p.URL + "/logout"
	}
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

// serveUserInfo answers the default user's claims to an access token it
// issued.
func (p *Provider) serveUserInfo(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	known, mutate := p.tokens[token], p.userInfo
	p.mu.Unlock()
	if !ok || !known {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		http.Error(w, "invalid token", http.StatusUnauthorized)
		return
	}
	claims := map[string]any{"sub": Subject, "email": Email, "name": Name}
	if mutate != nil {
		mutate(claims)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(claims)
}

// authorize logs the default user in without asking and redirects to the
// client with a code.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirectURI, err := url.Parse(q.Get("redirect_uri"))
	switch {
	case err != nil || !redirectURI.IsAbs():
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	case q.Get("client_id") != ClientID, q.Get("response_type") != "code",
		q.Get("code_challenge_method") != "S256", q.Get("code_challenge") == "",
		q.Get("state") == "", q.Get("nonce") == "":
		http.Error(w, "invalid authorization request: "+q.Encode(), http.StatusBadRequest)
		return
	}
	code := rand.Text()
	p.mu.Lock()
	p.grants[code] = grant{redirectURI: redirectURI.String(), challenge: q.Get("code_challenge"), nonce: q.Get("nonce")}
	p.mu.Unlock()

	back := redirectURI.Query()
	back.Set("code", code)
	back.Set("state", q.Get("state"))
	redirectURI.RawQuery = back.Encode()
	// Back to the client's redirect_uri, as a provider does.
	http.Redirect(w, r, redirectURI.String(), http.StatusFound) //nolint:gosec // G710: a test provider
}

// token exchanges a code for an ID token.
func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	id, secret, ok := r.BasicAuth()
	if !ok || id != ClientID || secret != ClientSecret || r.PostFormValue("client_secret") != "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	code := r.PostFormValue("code")
	p.mu.Lock()
	g, found := p.grants[code]
	delete(p.grants, code) // single use
	now, mutate := p.now(), p.claims
	p.mu.Unlock()

	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	switch {
	case r.PostFormValue("grant_type") != "authorization_code":
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	case !found, r.PostFormValue("redirect_uri") != g.redirectURI,
		base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}

	claims := map[string]any{
		"iss":   p.URL,
		"aud":   ClientID,
		"sub":   Subject,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
		"nonce": g.nonce,
		"email": Email,
		"name":  Name,
	}
	if mutate != nil {
		mutate(claims)
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	access := rand.Text()
	p.mu.Lock()
	p.tokens[access] = true
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     oidctest.SignIDToken(p.key, keyID, oidc.RS256, string(raw)),
	})
}

func oauthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
