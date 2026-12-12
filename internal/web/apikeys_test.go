package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/i18n"
)

var apiKeyValue = regexp.MustCompile(`ktn_([0-9a-f]{8})_[A-Z2-7]{26}`)

// createAPIKey creates a key from the settings and returns its full value,
// read on the page the creation leads to.
func (b *browser) createAPIKey(name, access string) string {
	b.t.Helper()
	mustSee(b.t, b.post("/settings/api-keys", url.Values{"name": {name}, "access": {access}}), "/settings/api-keys")
	key := apiKeyValue.FindString(b.page("/settings/api-keys"))
	if key == "" {
		b.t.Fatal("the new key is not shown")
	}
	return key
}

// pageEN gets a page in English, which must answer 200.
func (b *browser) pageEN(target string) string {
	b.t.Helper()
	rec := b.do(http.MethodGet, target, http.Header{"Accept-Language": {"en"}})
	if rec.Code != http.StatusOK {
		b.t.Fatalf("GET %s: %d\n%s", target, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func TestAPIKeysPage(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	if !strings.Contains(b.page("/settings"), `href="/settings/api-keys"`) {
		t.Error("the settings do not link to the API keys")
	}
	body := b.pageEN("/settings/api-keys")
	for _, want := range []string{"No key yet.", "http://localhost:8080/mcp"} {
		if !strings.Contains(body, want) {
			t.Errorf("page without %q:\n%s", want, body)
		}
	}

	key := b.createAPIKey("Claude Code", "write")
	// Shown once: the page shows only the prefix afterwards.
	body = b.pageEN("/settings/api-keys")
	if strings.Contains(body, key) || apiKeyValue.MatchString(body) {
		t.Error("the key is shown again")
	}
	prefix := apiKeyValue.FindStringSubmatch(key)[1]
	for _, want := range []string{"Claude Code", "ktn_" + prefix + "_…", "read and write", "never used"} {
		if !strings.Contains(body, want) {
			t.Errorf("page without %q:\n%s", want, body)
		}
	}

	keys := apikey.NewStore(a.db, a.clock.Now)
	k, err := keys.Authenticate(t.Context(), key)
	if err != nil || !k.CanWrite || k.Name != "Claude Code" {
		t.Fatalf("Authenticate = %+v, %v", k, err)
	}
	if err := keys.Log(t.Context(), apikey.Call{KeyID: k.ID, Tool: "list_wallets", Outcome: apikey.OK}); err != nil {
		t.Fatal(err)
	}
	body = b.pageEN("/settings/api-keys")
	for _, want := range []string{"last used on", "Latest calls", "list_wallets", "done"} {
		if !strings.Contains(body, want) {
			t.Errorf("page without %q:\n%s", want, body)
		}
	}

	// Another user neither sees nor revokes it.
	bob := a.loginAs(t, "Bob")
	if strings.Contains(bob.page("/settings/api-keys"), prefix) {
		t.Error("Bob sees Alice's key")
	}
	if rec := bob.post("/settings/api-keys/"+strconv.FormatInt(k.ID, 10)+"/revoke", nil); rec.Code != http.StatusNotFound {
		t.Errorf("Bob revokes Alice's key: %d", rec.Code)
	}
	mustSee(t, b.post("/settings/api-keys/"+strconv.FormatInt(k.ID, 10)+"/revoke", nil), "/settings/api-keys")
	if _, err := keys.Authenticate(t.Context(), key); err == nil {
		t.Error("the revoked key still works")
	}
	if strings.Contains(b.page("/settings/api-keys"), "ktn_"+prefix) {
		t.Error("the revoked key is still listed")
	}
}

func TestAPIKeyIsReadOnlyByDefault(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	key := b.createAPIKey("assistant", "")
	k, err := apikey.NewStore(a.db, a.clock.Now).Lookup(t.Context(), key)
	if err != nil || k.CanWrite {
		t.Fatalf("Lookup = %+v, %v", k, err)
	}
}

func TestAPIKeyCookieOfAnotherUserIsNotShown(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	key := b.createAPIKey("assistant", "read")
	bob := a.loginAs(t, "Bob")
	bob.cookies["kartenn_api_key"] = &http.Cookie{Name: "kartenn_api_key", Value: key, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
	rec := bob.do(http.MethodGet, "/settings/api-keys", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), key) {
		t.Errorf("Bob is shown Alice's key: %d", rec.Code)
	}
}

func TestCreateAPIKeyErrors(t *testing.T) {
	a := newApp(t, appOptions{})
	b := a.browser(t)
	b.mustLogin()
	en := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/settings/api-keys", strings.NewReader(form.Encode()))
		return b.send(req, http.Header{
			"Content-Type":    {"application/x-www-form-urlencoded"},
			"Sec-Fetch-Site":  {"same-origin"},
			"Accept-Language": {"en"},
		})
	}
	rec := en(url.Values{"name": {"  "}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "at most 50 characters") {
		t.Errorf("empty name: %d\n%s", rec.Code, rec.Body)
	}
	for range apikey.MaxKeys {
		b.createAPIKey("key", "read")
	}
	rec = en(url.Values{"name": {"one more"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "You have 20 keys already") {
		t.Errorf("too many keys: %d\n%s", rec.Code, rec.Body)
	}
}

func TestAPIKeyMessagesAreKnown(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range apikey.Outcomes {
		for _, lang := range b.Langs() {
			if key := "apikeys.outcome." + string(o); !b.Locale(lang).Has(key) {
				t.Errorf("key %q is missing from the %s catalog", key, lang)
			}
		}
	}
}

func TestMCPIsMounted(t *testing.T) {
	var got []string
	mcp := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
	})
	h := newTestServer(t, Options{MCP: mcp})
	for _, target := range []string{"/mcp", "/mcp/upload/abc"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || len(got) == 0 || got[len(got)-1] != target {
			t.Errorf("POST %s: %d, MCP got %v", target, rec.Code, got)
		}
	}
	// The page of another site cannot post to it.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader("{}"))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || len(got) != 2 {
		t.Errorf("cross-site POST: %d, MCP got %v", rec.Code, got)
	}
}
