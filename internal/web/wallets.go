package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Aohzan/kartenn/internal/auth"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/wallet"
)

const (
	// avatarColors is the number of avatar-N classes of app.css.
	avatarColors = 6
	// inviteCookie carries the token of an invite just created to the
	// wallet page it redirects to, which shows the link once.
	inviteCookie = "kartenn_invite"
	// inviteCookieTTL bounds the life of inviteCookie, should the redirect
	// not be followed.
	inviteCookieTTL = time.Minute
)

// walletNotices are the catalog keys of the ?error= codes of a wallet page.
var walletNotices = map[string]string{
	"last_owner": "wallets.error.last_owner",
	"not_empty":  "wallets.error.not_empty",
}

// Error pages of the wallet rules, for requests the interface does not offer.
var (
	notOwnerPage = errorPage{http.StatusForbidden, "error.not_owner.title", "error.not_owner.text"}
	personalPage = errorPage{http.StatusForbidden, "error.personal.title", "error.personal.text"}
)

// avatar is the round badge of a person: initials on a color.
type avatar struct {
	Initials string
	// Class is avatar-you for the logged in user, else avatar-N.
	Class string
}

// memberView is a member of a wallet, as the logged in user sees it.
type memberView struct {
	wallet.Member
	Display string
	Avatar  avatar
	You     bool
}

// inviteView is a pending invite with the name of its creator.
type inviteView struct {
	wallet.Invite
	By string
}

// walletView is a wallet of the sharing page.
type walletView struct {
	wallet.Wallet
	Members []memberView
	// Owners counts the owners: an owner is demoted only when there are
	// others.
	Owners int
	// Stack are the avatars of a folded wallet; More counts the members
	// left out of it.
	Stack []avatar
	More  int
	// Open tells that the page unfolds this wallet: its members, invites and
	// actions.
	Open bool
	// Invites are the pending invites, for an owner of an open wallet.
	Invites []inviteView
}

// walletsPage is the Data of templates/wallets.html.
type walletsPage struct {
	Wallets []walletView
	// Error is the catalog key of a refused action.
	Error string
	// InviteURL is the link of the invite just created, shown once.
	InviteURL string
	// InviteDays is how long an invite link stays valid.
	InviteDays int
}

// homePage is the Data of templates/home.html.
type homePage struct {
	Wallets []wallet.Wallet
	// Selected is the id of the wallet the cards are filtered on, 0 for all.
	Selected int64
}

// newWalletPage is the Data of templates/wallet_new.html.
type newWalletPage struct {
	Name      string
	Error     string
	MaxLength int
}

// leavePage is the Data of templates/wallet_leave.html.
type leavePage struct {
	Wallet wallet.Wallet
	// Deletes tells that the user is the last member: leaving deletes the
	// wallet. LastOwner tells that the user must promote a member first.
	// NotEmpty tells that the wallet holds cards: its last member cannot
	// leave it.
	Deletes, LastOwner, NotEmpty bool
}

// deletePage is the Data of templates/wallet_delete.html.
type deletePage struct {
	Wallet wallet.Wallet
	// Others counts the members who lose the wallet, the user aside.
	Others int
	// NotEmpty tells that the wallet holds cards: it cannot be deleted.
	NotEmpty bool
}

// invitePage is the Data of templates/invite.html.
type invitePage struct {
	Invite wallet.InvitePreview
	// InvitedBy is the name of the owner who created the link.
	InvitedBy string
	// Valid is false for an unknown, used, expired or revoked link.
	Valid bool
}

// home serves GET /: the cards of every wallet, or of ?wallet=<id>.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	page := homePage{}
	if raw := r.URL.Query().Get("wallet"); raw != "" {
		id, ok := parseID(raw)
		if !ok {
			s.renderError(w, r, http.StatusNotFound)
			return
		}
		page.Selected = id
	}
	wallets, err := s.opts.Wallets.List(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page.Wallets = wallets
	if page.Selected != 0 && !containsWallet(wallets, page.Selected) {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "home", page)
}

// wallets serves GET /wallets: the user's wallets, folded.
func (s *Server) wallets(w http.ResponseWriter, r *http.Request) {
	s.renderWallets(w, r, 0)
}

// wallet serves GET /wallets/{id}: the sharing page, with this wallet open,
// and the link of an invite just created.
func (s *Server) wallet(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.renderWallets(w, r, id)
}

// renderWallets renders the sharing page with the wallet open unfolded (0
// for none).
func (s *Server) renderWallets(w http.ResponseWriter, r *http.Request, open int64) {
	ctx := r.Context()
	user := userFrom(ctx)
	l := s.locale(r)
	wallets, err := s.opts.Wallets.List(ctx, user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if open != 0 && !containsWallet(wallets, open) {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	page := walletsPage{
		InviteDays: int(wallet.InviteTTL / (24 * time.Hour)),
		Error:      walletNotices[r.URL.Query().Get("error")],
	}
	for _, wl := range wallets {
		v := newWalletView(l, wl, user)
		if wl.ID == open {
			v.Open = true
			if wl.IsOwner() && !wl.Personal {
				invites, err := s.opts.Wallets.Invites(ctx, user.ID, wl.ID)
				if err != nil {
					s.serverError(w, r, err)
					return
				}
				for _, inv := range invites {
					v.Invites = append(v.Invites, inviteView{Invite: inv, By: displayName(l, inv.CreatedBy)})
				}
				if page.InviteURL, err = s.newInvite(w, r, wl.ID); err != nil {
					s.serverError(w, r, err)
					return
				}
			}
		}
		page.Wallets = append(page.Wallets, v)
	}
	s.render(w, r, http.StatusOK, "wallets", page)
}

// newInvite returns the link of the invite of the wallet just created by
// this browser, once: the cookie that carried it is cleared.
func (s *Server) newInvite(w http.ResponseWriter, r *http.Request, walletID int64) (string, error) {
	token := s.cookie(r, inviteCookie)
	if token == "" {
		return "", nil
	}
	p, err := s.opts.Wallets.Invite(r.Context(), userFrom(r.Context()).ID, token)
	switch {
	case errors.Is(err, wallet.ErrInvalidInvite):
		s.clearCookie(w, inviteCookie)
		return "", nil
	case err != nil:
		return "", err
	case p.WalletID != walletID:
		return "", nil // the link of another wallet, shown there
	}
	s.clearCookie(w, inviteCookie)
	return s.inviteURL(r, token), nil
}

// newWallet serves GET /wallets/new: the form of a new shared wallet.
func (s *Server) newWallet(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "wallet_new", newWalletPage{MaxLength: wallet.MaxNameLength})
}

// createWallet serves POST /wallets.
func (s *Server) createWallet(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	name := r.PostFormValue("name")
	id, err := s.opts.Wallets.Create(r.Context(), user.ID, name)
	if errors.Is(err, wallet.ErrInvalidName) {
		s.render(w, r, http.StatusBadRequest, "wallet_new", newWalletPage{
			Name: name, Error: "wallets.new.invalid", MaxLength: wallet.MaxNameLength,
		})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "wallet created", "wallet", id, "user", user.ID)
	redirect(w, r, walletPath(id))
}

// createInvite serves POST /wallets/{id}/invites, then sends the browser to
// the wallet page, which shows the new link once: a refresh of that page
// creates no other link. The database keeps only the link's hash, so the
// token goes there in a short-lived cookie.
func (s *Server) createInvite(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	token, err := s.opts.Wallets.CreateInvite(r.Context(), user.ID, id)
	if err != nil {
		s.walletError(w, r, id, err)
		return
	}
	slog.InfoContext(r.Context(), "invite created", "wallet", id, "user", user.ID)
	s.setCookie(w, inviteCookie, token, inviteCookieTTL)
	redirect(w, r, walletPath(id))
}

// revokeInvite serves POST /wallets/{id}/invites/{invite}/revoke.
func (s *Server) revokeInvite(w http.ResponseWriter, r *http.Request) {
	s.walletAction(w, r, "invite", s.opts.Wallets.RevokeInvite)
}

// promoteMember serves POST /wallets/{id}/members/{member}/promote.
func (s *Server) promoteMember(w http.ResponseWriter, r *http.Request) {
	s.walletAction(w, r, "member", s.opts.Wallets.Promote)
}

// demoteMember serves POST /wallets/{id}/members/{member}/demote.
func (s *Server) demoteMember(w http.ResponseWriter, r *http.Request) {
	s.walletAction(w, r, "member", s.opts.Wallets.Demote)
}

// removeMember serves POST /wallets/{id}/members/{member}/remove.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	s.walletAction(w, r, "member", s.opts.Wallets.RemoveMember)
}

// walletAction runs an action of the store on the {param} of the wallet
// {id}, then shows the wallet again.
func (s *Server) walletAction(w http.ResponseWriter, r *http.Request, param string,
	action func(ctx context.Context, user, walletID, target int64) error,
) {
	id, ok := parseID(r.PathValue("id"))
	target, ok2 := parseID(r.PathValue(param))
	if !ok || !ok2 {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := action(r.Context(), user.ID, id, target); err != nil {
		s.walletError(w, r, id, err)
		return
	}
	slog.InfoContext(r.Context(), "wallet changed", "wallet", id, "user", user.ID, "action", r.Pattern)
	redirect(w, r, walletPath(id))
}

// confirmLeave serves GET /wallets/{id}/leave: what leaving would do.
func (s *Server) confirmLeave(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	wl, err := s.opts.Wallets.Get(r.Context(), user.ID, id)
	if err != nil {
		s.walletError(w, r, id, err)
		return
	}
	if wl.Personal {
		s.renderErrorPage(w, r, personalPage)
		return
	}
	page := leavePage{
		Wallet:    wl,
		Deletes:   len(wl.Members) == 1,
		LastOwner: len(wl.Members) > 1 && wl.IsOwner() && wl.Owners() == 1,
	}
	if page.Deletes {
		if page.NotEmpty, err = s.notEmpty(r, user.ID, id); err != nil {
			s.walletError(w, r, id, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, "wallet_leave", page)
}

// leaveWallet serves POST /wallets/{id}/leave.
func (s *Server) leaveWallet(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	deleted, err := s.opts.Wallets.Leave(r.Context(), user.ID, id)
	if err != nil {
		s.walletError(w, r, id, err)
		return
	}
	slog.InfoContext(r.Context(), "wallet left", "wallet", id, "user", user.ID, "deleted", deleted)
	redirect(w, r, "/wallets")
}

// confirmDelete serves GET /wallets/{id}/delete: what deleting would do,
// for an owner.
func (s *Server) confirmDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	wl, err := s.opts.Wallets.Get(r.Context(), user.ID, id)
	switch {
	case err != nil:
		s.walletError(w, r, id, err)
		return
	case wl.Personal:
		s.renderErrorPage(w, r, personalPage)
		return
	case !wl.IsOwner():
		s.renderErrorPage(w, r, notOwnerPage)
		return
	}
	page := deletePage{Wallet: wl, Others: len(wl.Members) - 1}
	if page.NotEmpty, err = s.notEmpty(r, user.ID, id); err != nil {
		s.walletError(w, r, id, err)
		return
	}
	s.render(w, r, http.StatusOK, "wallet_delete", page)
}

// deleteWallet serves POST /wallets/{id}/delete.
func (s *Server) deleteWallet(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Wallets.Delete(r.Context(), user.ID, id); err != nil {
		s.walletError(w, r, id, err)
		return
	}
	slog.InfoContext(r.Context(), "wallet deleted", "wallet", id, "user", user.ID)
	redirect(w, r, "/wallets")
}

// notEmpty tells whether the wallet holds cards, which keep it from being
// deleted.
func (s *Server) notEmpty(r *http.Request, userID, walletID int64) (bool, error) {
	err := s.opts.Wallets.Deletable(r.Context(), userID, walletID)
	if errors.Is(err, wallet.ErrNotEmpty) {
		return true, nil
	}
	return false, err
}

// invite serves GET /invites/{token}: whom the link invites, and to which
// wallet. Joining requires to log in, which comes back here.
func (s *Server) invite(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	p, err := s.opts.Wallets.Invite(r.Context(), userFrom(r.Context()).ID, token)
	if errors.Is(err, wallet.ErrInvalidInvite) {
		s.render(w, r, http.StatusNotFound, "invite", invitePage{})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "invite", invitePage{
		Invite: p, InvitedBy: displayName(s.locale(r), p.InvitedBy), Valid: true,
	})
}

// joinWallet serves POST /invites/{token}.
func (s *Server) joinWallet(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	id, err := s.opts.Wallets.Join(r.Context(), user.ID, r.PathValue("token"))
	if errors.Is(err, wallet.ErrInvalidInvite) {
		s.render(w, r, http.StatusNotFound, "invite", invitePage{})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "wallet joined", "wallet", id, "user", user.ID)
	redirect(w, r, walletPath(id))
}

// walletError answers a refused wallet action: 404 to a non-member, as for
// a wallet that does not exist.
func (s *Server) walletError(w http.ResponseWriter, r *http.Request, walletID int64, err error) {
	switch {
	case errors.Is(err, wallet.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound)
	case errors.Is(err, wallet.ErrNotOwner):
		s.renderErrorPage(w, r, notOwnerPage)
	case errors.Is(err, wallet.ErrPersonal):
		s.renderErrorPage(w, r, personalPage)
	case errors.Is(err, wallet.ErrLastOwner):
		redirect(w, r, walletPath(walletID)+"?error=last_owner")
	case errors.Is(err, wallet.ErrNotEmpty):
		redirect(w, r, walletPath(walletID)+"?error=not_empty")
	default:
		s.serverError(w, r, err)
	}
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	// The route's pattern, not its path: /invites/{token} holds a secret.
	slog.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
	s.renderError(w, r, http.StatusInternalServerError)
}

// inviteURL is the absolute link of an invite, to send to the invited person.
func (s *Server) inviteURL(r *http.Request, token string) string {
	if s.opts.BaseURL != nil {
		return s.opts.BaseURL.JoinPath("invites", token).String()
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/invites/" + token
}

func newWalletView(l *i18n.Locale, wl wallet.Wallet, user *auth.User) walletView {
	v := walletView{Wallet: wl, Owners: wl.Owners()}
	for _, m := range wl.Members {
		mv := memberView{Member: m, Display: displayName(l, m.Person), You: m.UserID == user.ID}
		mv.Avatar = newAvatar(mv.Display, m.UserID, mv.You)
		v.Members = append(v.Members, mv)
	}
	// Three avatars, or two and the count of the others, as in the mockup.
	shown := len(v.Members)
	if shown > 3 {
		shown = 2
		v.More = len(v.Members) - shown
	}
	for _, m := range v.Members[:shown] {
		v.Stack = append(v.Stack, m.Avatar)
	}
	return v
}

func newAvatar(name string, userID int64, you bool) avatar {
	a := avatar{Initials: initials(name), Class: "avatar-you"}
	if !you {
		a.Class = "avatar-" + strconv.FormatInt(userID%avatarColors, 10)
	}
	return a
}

// displayName is the name of a person, else their email, else a
// translated placeholder.
func displayName(l *i18n.Locale, p wallet.Person) string {
	switch {
	case strings.TrimSpace(p.Name) != "":
		return p.Name
	case p.Email != "":
		return p.Email
	}
	return l.T("people.no_name")
}

// initials returns the first letters of the first two words of name, in
// upper case: "AB" for "Alice B.".
func initials(name string) string {
	var out []rune
	for _, word := range strings.Fields(name) {
		r, _ := utf8.DecodeRuneInString(word)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

func containsWallet(wallets []wallet.Wallet, id int64) bool {
	for _, wl := range wallets {
		if wl.ID == id {
			return true
		}
	}
	return false
}

// parseID parses a positive database id of a path or query.
func parseID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0 && strconv.FormatInt(id, 10) == s
}

func walletPath(id int64) string {
	return fmt.Sprintf("/wallets/%d", id)
}
