// Package auth logs users in with an OpenID Connect provider and keeps their
// server-side sessions.
package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Errors of a login callback. Each wraps the cause, which is only logged.
var (
	// ErrState means that the callback does not match the attempt this
	// browser started: missing, expired or replayed attempt, or a forged
	// callback.
	ErrState = errors.New("login state mismatch")
	// ErrDenied means that the provider answered with an error, such as
	// access_denied.
	ErrDenied = errors.New("login denied by the provider")
	// ErrInvalidToken means that the ID token is missing, badly signed,
	// expired, for another client, or carries another nonce.
	ErrInvalidToken = errors.New("invalid ID token")
	// ErrUnavailable means that the provider cannot be reached, or that its
	// token endpoint refused the code (also a wrong client secret).
	ErrUnavailable = errors.New("login provider unavailable")
)

// OIDCConfig configures the OpenID Connect client.
type OIDCConfig struct {
	Issuer, ClientID, ClientSecret string
	// RedirectURL is <base URL>/auth/callback, registered at the provider.
	RedirectURL string
	// PostLogoutRedirectURL is where the provider sends the browser back
	// after logging out through its end_session_endpoint (<base URL>/login);
	// empty to skip that endpoint, FallbackLogoutURL still applies.
	PostLogoutRedirectURL string
	// FallbackLogoutURL ends the session at a provider that announces no
	// end_session_endpoint, such as Authelia's /logout; empty for none.
	FallbackLogoutURL string
	// HTTPClient calls the provider; nil means a client with a 10 s timeout.
	HTTPClient *http.Client
	// Now is the clock that checks the ID token expiry; nil means time.Now.
	Now func() time.Time
}

// OIDC runs the authorization code flow with PKCE, state and nonce.
//
// The provider's discovery document is fetched on the first login and kept
// once it succeeds, so that Kartenn starts even when the provider is down.
type OIDC struct {
	cfg      OIDCConfig
	provider atomic.Pointer[provider]
}

type provider struct {
	oidc     *oidc.Provider
	oauth2   oauth2.Config
	verifier *oidc.IDTokenVerifier
	// endSession is the end_session_endpoint, empty when not announced.
	endSession string
}

// NewOIDC returns a client for cfg; it does not contact the provider yet.
func NewOIDC(cfg OIDCConfig) (*OIDC, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
		return nil, errors.New("auth: issuer, client id, client secret and redirect URL are required")
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &OIDC{cfg: cfg}, nil
}

// ProviderName is the host of the issuer, shown on the login button.
func (o *OIDC) ProviderName() string {
	u, err := url.Parse(o.cfg.Issuer)
	if err != nil || u.Host == "" {
		return o.cfg.Issuer
	}
	return u.Hostname()
}

// discover returns the provider, fetching its discovery document if needed.
// No lock is held during the fetch: concurrent first logins may each fetch
// it, and the first one kept wins.
func (o *OIDC) discover(ctx context.Context) (*provider, error) {
	if p := o.provider.Load(); p != nil {
		return p, nil
	}
	// The client in the context also fetches the signing keys later on.
	op, err := oidc.NewProvider(oidc.ClientContext(ctx, o.cfg.HTTPClient), o.cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: discovery: %w", ErrUnavailable, err)
	}
	var extra struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := op.Claims(&extra); err != nil {
		return nil, fmt.Errorf("%w: discovery: %w", ErrUnavailable, err)
	}
	endpoint := op.Endpoint()
	// client_secret_basic, without trying client_secret_post first.
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	p := &provider{
		oidc: op,
		oauth2: oauth2.Config{
			ClientID:     o.cfg.ClientID,
			ClientSecret: o.cfg.ClientSecret,
			Endpoint:     endpoint,
			RedirectURL:  o.cfg.RedirectURL,
			Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
		},
		verifier:   op.Verifier(&oidc.Config{ClientID: o.cfg.ClientID, Now: o.cfg.Now}),
		endSession: extra.EndSession,
	}
	o.provider.CompareAndSwap(nil, p)
	return o.provider.Load(), nil
}

// LogoutURL returns where to send the browser to end the session at the
// provider too: its end_session_endpoint when available, else
// FallbackLogoutURL, "" when there is neither.
func (o *OIDC) LogoutURL(ctx context.Context) string {
	if end := o.endSessionURL(ctx); end != "" {
		return end
	}
	return o.cfg.FallbackLogoutURL
}

// endSessionURL returns the provider's end_session_endpoint, with the client
// id and the post-logout redirection (RP-initiated logout). It returns ""
// when the provider announces none, cannot be reached, or
// PostLogoutRedirectURL is empty.
func (o *OIDC) endSessionURL(ctx context.Context) string {
	if o.cfg.PostLogoutRedirectURL == "" {
		return ""
	}
	p, err := o.discover(ctx)
	if err != nil || p.endSession == "" {
		return ""
	}
	u, err := url.Parse(p.endSession)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	q := u.Query()
	q.Set("client_id", o.cfg.ClientID)
	q.Set("post_logout_redirect_uri", o.cfg.PostLogoutRedirectURL)
	u.RawQuery = q.Encode()
	return u.String()
}

// Attempt holds the secrets of one login, kept by the browser between the
// redirection to the provider and the callback.
type Attempt struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
}

// NewAttempt draws a random state, nonce and PKCE verifier.
func NewAttempt() Attempt {
	return Attempt{State: randomToken(), Nonce: randomToken(), Verifier: oauth2.GenerateVerifier()}
}

// AuthCodeURL returns the provider's authorization URL for the attempt.
func (o *OIDC) AuthCodeURL(ctx context.Context, a Attempt) (string, error) {
	p, err := o.discover(ctx)
	if err != nil {
		return "", err
	}
	return p.oauth2.AuthCodeURL(a.State, oidc.Nonce(a.Nonce), oauth2.S256ChallengeOption(a.Verifier)), nil
}

// Identity is the user the provider vouches for.
type Identity struct {
	Issuer, Subject string
	// Email may be empty; Name never is.
	Email, Name string
}

// Callback checks the query of the callback against the attempt, exchanges
// the code and verifies the ID token.
func (o *OIDC) Callback(ctx context.Context, a Attempt, query url.Values) (Identity, error) {
	if a.State == "" || subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(a.State)) != 1 {
		return Identity{}, ErrState
	}
	if e := query.Get("error"); e != "" {
		return Identity{}, fmt.Errorf("%w: %s %s", ErrDenied, e, query.Get("error_description"))
	}
	code := query.Get("code")
	if code == "" {
		return Identity{}, fmt.Errorf("%w: no code", ErrDenied)
	}
	p, err := o.discover(ctx)
	if err != nil {
		return Identity{}, err
	}

	ctx = oidc.ClientContext(ctx, o.cfg.HTTPClient)
	token, err := p.oauth2.Exchange(ctx, code, oauth2.VerifierOption(a.Verifier))
	if err != nil {
		return Identity{}, fmt.Errorf("%w: token endpoint: %w", ErrUnavailable, err)
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok || raw == "" {
		return Identity{}, fmt.Errorf("%w: the token response has no id_token", ErrInvalidToken)
	}
	idToken, err := p.verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(a.Nonce)) != 1 {
		return Identity{}, fmt.Errorf("%w: nonce mismatch", ErrInvalidToken)
	}

	if idToken.Subject == "" {
		return Identity{}, fmt.Errorf("%w: no sub claim", ErrInvalidToken)
	}

	var claims profile
	if err := idToken.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("%w: claims: %w", ErrInvalidToken, err)
	}
	// Authelia (since 4.39), among others, leaves the profile out of the ID
	// token unless a claims policy adds it: the UserInfo endpoint fills in
	// what the ID token lacks.
	if (claims.Email == "" || claims.Name == "" && claims.PreferredUsername == "") && p.oidc.UserInfoEndpoint() != "" {
		info, err := p.oidc.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return Identity{}, fmt.Errorf("%w: userinfo: %w", ErrUnavailable, err)
		}
		if info.Subject != idToken.Subject {
			return Identity{}, fmt.Errorf("%w: the userinfo sub differs from the ID token's", ErrInvalidToken)
		}
		var more profile
		if err := info.Claims(&more); err != nil {
			return Identity{}, fmt.Errorf("%w: userinfo claims: %w", ErrInvalidToken, err)
		}
		claims.Email = cmp.Or(claims.Email, more.Email)
		claims.Name = cmp.Or(claims.Name, more.Name)
		claims.PreferredUsername = cmp.Or(claims.PreferredUsername, more.PreferredUsername)
	}
	return Identity{
		Issuer:  idToken.Issuer,
		Subject: idToken.Subject,
		Email:   claims.Email,
		Name:    cmp.Or(claims.Name, claims.PreferredUsername, claims.Email, idToken.Subject),
	}, nil
}

// profile holds the claims Kartenn keeps, from the ID token or UserInfo.
type profile struct {
	Email             string `json:"email"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
}

// randomToken returns 32 random bytes, base64url encoded.
func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails, see crypto/rand
	return base64.RawURLEncoding.EncodeToString(b)
}
