package web

import (
	"net/http"

	"github.com/Aohzan/kartenn/internal/wallet"
)

// settingsPage is the Data of templates/settings.html.
type settingsPage struct {
	// Name and Avatar stand for the user.
	Name   string
	Avatar avatar
	// Provider is the host of the provider the user logs in with.
	Provider string
}

// settings serves GET /settings: the user's account and the settings of
// the device, kept by the browser (js/settings.js).
func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	name := displayName(s.locale(r), wallet.Person{Name: user.Name, Email: user.Email})
	s.render(w, r, http.StatusOK, "settings", settingsPage{
		Name: name, Avatar: newAvatar(name, user.ID, true), Provider: s.opts.OIDC.ProviderName(),
	})
}
