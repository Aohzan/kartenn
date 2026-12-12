package web

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// langCookie keeps the language chosen by a browser that is not logged in.
const langCookie = "kartenn_lang"

// langCookieAge is how long a browser keeps the language chosen.
const langCookieAge = 365 * 24 * time.Hour

// language is a choice of the language switch of the footer: a tag of the
// catalogs and its name in that language.
type language struct {
	Tag, Name string
}

// setLanguage serves POST /language: lang is the tag of a catalog, or
// empty to follow the browser again; next is the page to come back to. The
// choice goes to the user's setting when logged in, and to a cookie in any
// case, for the pages without session; following the browser clears both.
func (s *Server) setLanguage(w http.ResponseWriter, r *http.Request) {
	lang := r.PostFormValue("lang")
	if lang != "" && s.opts.I18n.Locale(lang) == nil {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	sess, err := s.session(w, r)
	if err != nil {
		slog.ErrorContext(r.Context(), "session", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if sess != nil {
		if err := s.opts.Users.SetLocale(r.Context(), sess.User.ID, lang); err != nil {
			s.serverError(w, r, err)
			return
		}
		slog.InfoContext(r.Context(), "language changed", "user", sess.User.ID, "lang", lang)
	}
	if lang == "" {
		s.clearCookie(w, langCookie)
	} else {
		s.setCookie(w, langCookie, lang, langCookieAge)
	}
	redirect(w, r, backTo(r.PostFormValue("next")))
}

// languageSetting is the language chosen for the request, a tag of the
// catalogs: the user's own setting, then the choice of a browser without
// session. Empty follows the browser.
func (s *Server) languageSetting(r *http.Request) string {
	var setting string
	if u := userFrom(r.Context()); u != nil {
		setting = u.Locale
	} else if l, ok := r.Context().Value(localeKey{}).(string); ok {
		setting = l
	}
	if setting == "" {
		setting = s.cookie(r, langCookie)
	}
	if s.opts.I18n.Locale(setting) == nil {
		return ""
	}
	return setting
}

// backTo is the local page to come back to after a change of language:
// next as safeNext keeps it, or the login page with its own next.
func backTo(next string) string {
	if next == "/login" || strings.HasPrefix(next, "/login?") {
		u, err := url.Parse(next)
		if err != nil {
			return "/login"
		}
		if back := safeNext(u.Query().Get("next")); back != "/" {
			return "/login?next=" + url.QueryEscape(back)
		}
		return "/login"
	}
	return safeNext(next)
}
