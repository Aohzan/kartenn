package web

import (
	"net/http"
	"strconv"

	"github.com/Aohzan/kartenn/internal/notify"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// settingsPage is the Data of templates/settings.html.
type settingsPage struct {
	// Name and Avatar stand for the user.
	Name   string
	Avatar avatar
	// Provider is the host of the provider the user logs in with.
	Provider string
	// PushKey is the VAPID public key that devices subscribe with, empty
	// when the instance cannot send notifications.
	PushKey string
	// Reminders are the thresholds of the expiry reminders, and whether
	// the user wants them.
	Reminders []reminderToggle
}

// reminderToggle is a threshold of the expiry reminders.
type reminderToggle struct {
	Days int
	On   bool
}

// settings serves GET /settings: the user's account and the settings of
// the device, kept by the browser (js/settings.js).
func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	name := displayName(s.locale(r), wallet.Person{Name: user.Name, Email: user.Email})
	page := settingsPage{Name: name, Avatar: newAvatar(name, user.ID, true), Provider: s.opts.OIDC.ProviderName()}
	if s.opts.Push != nil {
		page.PushKey = s.opts.Push.PublicKey()
		prefs, err := s.opts.Push.Store().Prefs(r.Context(), user.ID)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		for _, days := range notify.Thresholds {
			page.Reminders = append(page.Reminders, reminderToggle{Days: days, On: prefs[days]})
		}
	}
	s.render(w, r, http.StatusOK, "settings", page)
}

// setReminders serves POST /settings/reminders: d<days>=on or off turns
// the reminders of a threshold on or off, then back to the settings.
func (s *Server) setReminders(w http.ResponseWriter, r *http.Request) {
	if s.opts.Push == nil {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	for _, days := range notify.Thresholds {
		var on bool
		switch r.PostFormValue("d" + strconv.Itoa(days)) {
		case "on":
			on = true
		case "off":
		default:
			continue
		}
		if err := s.opts.Push.Store().SetPref(r.Context(), user.ID, days, on); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	redirect(w, r, "/settings#reminders")
}
