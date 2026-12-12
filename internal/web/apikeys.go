package web

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Aohzan/kartenn/internal/apikey"
)

const (
	// apiKeyCookie carries a key just created to the page that shows it
	// once: the database keeps only the hash of its secret.
	apiKeyCookie = "kartenn_api_key" //nolint:gosec // G101: the name of a cookie
	// apiKeyCookieTTL bounds the life of apiKeyCookie, should the redirect
	// not be followed.
	apiKeyCookieTTL = time.Minute
	// apiCallsShown is how many of the latest calls the page lists.
	apiCallsShown = 20
)

// apiKeysPage is the Data of templates/api_keys.html.
type apiKeysPage struct {
	Keys  []apikey.Key
	Calls []apikey.Call
	// MCPURL is the URL of the MCP server.
	MCPURL string
	// New is the key just created, shown once; NewValue its full value and
	// Command the command that adds the server to Claude Code with it.
	New      *apikey.Key
	NewValue string
	Command  string
	// Name and Write are the values of the form, Error the catalog key of
	// its error and ErrorArg the argument of its message.
	Name      string
	Write     bool
	Error     string
	ErrorArg  int
	MaxLength int
}

// apiKeys serves GET /settings/api-keys: the keys of the user, the key
// just created and the latest calls.
func (s *Server) apiKeys(w http.ResponseWriter, r *http.Request) {
	page := apiKeysPage{}
	if raw := s.cookie(r, apiKeyCookie); raw != "" {
		s.clearCookie(w, apiKeyCookie)
		k, err := s.opts.APIKeys.Lookup(r.Context(), raw)
		if err == nil && k.UserID == userFrom(r.Context()).ID {
			page.New, page.NewValue = &k, raw
			page.Command = "claude mcp add --transport http kartenn " + s.mcpURL(r) + ` --header "Authorization: Bearer ` + raw + `"`
		}
	}
	s.renderAPIKeys(w, r, http.StatusOK, page)
}

func (s *Server) renderAPIKeys(w http.ResponseWriter, r *http.Request, status int, page apiKeysPage) {
	user := userFrom(r.Context())
	var err error
	if page.Keys, err = s.opts.APIKeys.List(r.Context(), user.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	if page.Calls, err = s.opts.APIKeys.Calls(r.Context(), user.ID, apiCallsShown); err != nil {
		s.serverError(w, r, err)
		return
	}
	page.MCPURL = s.mcpURL(r)
	page.MaxLength = apikey.MaxName
	s.render(w, r, status, "api_keys", page)
}

// mcpURL is the URL of the MCP server, under the base URL of the instance.
func (s *Server) mcpURL(r *http.Request) string {
	if s.opts.BaseURL != nil {
		return s.opts.BaseURL.JoinPath("/mcp").String()
	}
	return "http://" + r.Host + "/mcp"
}

// createAPIKey serves POST /settings/api-keys, then sends the browser to
// the page, which shows the new key once: a refresh of that page creates
// no other key.
func (s *Server) createAPIKey(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	name, write := r.PostFormValue("name"), r.PostFormValue("access") == "write"
	k, raw, err := s.opts.APIKeys.Create(r.Context(), user.ID, name, write)
	page := apiKeysPage{Name: name, Write: write}
	switch {
	case errors.Is(err, apikey.ErrInvalidName):
		page.Error, page.ErrorArg = "apikeys.invalid.name", apikey.MaxName
	case errors.Is(err, apikey.ErrTooMany):
		page.Error, page.ErrorArg = "apikeys.invalid.count", apikey.MaxKeys
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	if page.Error != "" {
		s.renderAPIKeys(w, r, http.StatusBadRequest, page)
		return
	}
	slog.InfoContext(r.Context(), "api key created", "key", k.ID, "prefix", k.Prefix, "write", k.CanWrite, "user", user.ID)
	s.setCookie(w, apiKeyCookie, raw, apiKeyCookieTTL)
	redirect(w, r, "/settings/api-keys")
}

// revokeAPIKey serves POST /settings/api-keys/{id}/revoke.
func (s *Server) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	err := s.opts.APIKeys.Revoke(r.Context(), user.ID, id)
	switch {
	case errors.Is(err, apikey.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound)
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "api key revoked", "key", id, "user", user.ID)
	redirect(w, r, "/settings/api-keys")
}
