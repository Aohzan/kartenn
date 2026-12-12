package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/i18n"
)

// offlineSnapshot is what a device that opted in keeps of the cards of its
// user, to show the home list and the card pages without network
// (js/snapshot.js). Its texts are in the user's language.
type offlineSnapshot struct {
	// User is the user the snapshot belongs to.
	User int64 `json:"user"`
	// Updated tells when the snapshot was taken; Count how many cards it holds.
	Updated string        `json:"updated"`
	Count   string        `json:"count"`
	Cards   []offlineCard `json:"cards"`
}

// offlineCard is a card of the snapshot: what the checkout needs, codes
// included, never its attachments.
type offlineCard struct {
	ID    int64     `json:"id"`
	Kind  card.Kind `json:"kind"`
	Brand string    `json:"brand"`
	// Color and OnColor are the brand's colors, "#rrggbb".
	Color   string `json:"color"`
	OnColor string `json:"onColor"`
	// Logo is the URL of the brand's logo, empty without one. It changes
	// with the brand's version: the device fetches it again after an edit
	// of the brand only.
	Logo   string `json:"logo,omitempty"`
	Label  string `json:"label,omitempty"`
	Wallet string `json:"wallet"`
	// Balance (gift cards) and FaceValue are in cents.
	Balance   int64 `json:"balance"`
	FaceValue int64 `json:"faceValue"`
	// ExpiresOn is the last valid day, YYYY-MM-DD, empty when none.
	ExpiresOn string `json:"expiresOn,omitempty"`
	// Amount and Sub are the texts of the home list and of the card page:
	// the amount and the line under it.
	Amount string `json:"amount,omitempty"`
	Sub    string `json:"sub"`
	Last4  string `json:"last4,omitempty"`
	Number string `json:"number,omitempty"`
	// NumberGroups is the number in groups of 4 characters.
	NumberGroups  string `json:"numberGroups,omitempty"`
	PIN           string `json:"pin,omitempty"`
	BarcodeFormat string `json:"barcodeFormat,omitempty"`
	BarcodeValue  string `json:"barcodeValue,omitempty"`
	// Barcode is the URL of the image (barcodeURL), which changes with the
	// card's version: the device fetches it again after an edit only.
	Barcode    string `json:"barcode,omitempty"`
	BarcodeAlt string `json:"barcodeAlt,omitempty"`
	// Square tells that the barcode is a matrix, drawn smaller.
	Square bool `json:"square,omitempty"`
}

// sessionKey is the context key of the hash of the session's token, set by
// requireSession.
type sessionKey struct{}

// sessionFrom returns the hash of the session of a request served by
// requireSession.
func sessionFrom(ctx context.Context) []byte {
	h, _ := ctx.Value(sessionKey{}).([]byte)
	return h
}

// requireSession serves next to logged in users only, like requireUser,
// but answers 401 to the others: the requests of scripts must not follow
// a redirection to the login page. The hash of the session is in the
// context (sessionFrom).
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.session(w, r)
		if err != nil {
			slog.ErrorContext(r.Context(), "session", "error", err)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if sess == nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), userKey{}, &sess.User)
		next(w, r.WithContext(context.WithValue(ctx, sessionKey{}, sess.Hash)))
	}
}

// offlineCards serves GET /offline/cards: the snapshot of the active cards
// of the user, those the checkout may still take: not archived, expired,
// spent nor used, with a code to show.
func (s *Server) offlineCards(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	l := s.locale(r)
	cards, err := s.opts.Cards.List(ctx, user.ID, card.Filter{})
	if err != nil {
		s.snapshotError(w, r, err)
		return
	}
	brands, err := s.opts.Catalog.Brands(ctx)
	if err != nil {
		s.snapshotError(w, r, err)
		return
	}
	colors := make(map[int64][2]string, len(brands))
	for _, b := range brands {
		colors[b.ID] = [2]string{b.Color, b.OnColor()}
	}
	out := offlineSnapshot{User: user.ID, Cards: []offlineCard{}}
	for _, c := range cards {
		v := s.newCardView(c)
		if v.Expired || v.Used() || !v.HasCodes() {
			continue
		}
		secrets, err := s.opts.Cards.Secrets(ctx, user.ID, c.ID)
		if errors.Is(err, card.ErrNotFound) {
			continue // deleted, or its wallet left, since the list
		}
		if err != nil {
			s.snapshotError(w, r, err)
			return
		}
		oc := newOfflineCard(l, v, secrets)
		oc.Color, oc.OnColor = colors[c.BrandID][0], colors[c.BrandID][1]
		out.Cards = append(out.Cards, oc)
	}
	now := s.now().In(s.opts.TimeZone)
	out.Updated = l.T("offline.updated", l.Date(now), now.Format("15:04"))
	out.Count = l.N("offline.count", len(out.Cards))
	body, err := json.Marshal(out)
	if err != nil {
		s.snapshotError(w, r, err)
		return
	}
	// Who got the codes of which cards, one line per copy; never the codes.
	ids := make([]int64, len(out.Cards))
	for i, c := range out.Cards {
		ids[i] = c.ID
	}
	slog.InfoContext(ctx, "offline copy sent", "user", user.ID, "count", len(ids), "cards", ids)
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Content-Language", l.Lang())
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(body) // only fails when the client is gone
}

// newOfflineCard is the snapshot of a card, with its texts in the user's
// language, as the home list and the card page write them.
func newOfflineCard(l *i18n.Locale, v cardView, secrets card.Secrets) offlineCard {
	oc := offlineCard{
		ID: v.ID, Kind: v.Kind, Brand: v.Brand, Logo: v.LogoURL(), Label: v.Label, Wallet: v.WalletName,
		Balance: v.Balance(), FaceValue: v.FaceValue, Last4: v.Last4,
		Number: secrets.Number, NumberGroups: groupCode(secrets.Number), PIN: secrets.PIN,
	}
	if v.WalletPersonal {
		oc.Wallet = l.T("wallets.personal")
	}
	var sub []string
	if v.Label != "" {
		sub = append(sub, v.Label)
	}
	switch {
	case v.Kind == card.Gift:
		oc.Amount = l.Money(v.Balance())
	case v.Kind == card.Voucher && v.FaceValue > 0:
		oc.Amount = l.Money(v.FaceValue)
	case v.Kind == card.Voucher:
		oc.Amount = l.T("cards.kind.voucher.short")
	}
	if v.HasExpiry() {
		oc.ExpiresOn = v.ExpiresOn.Format(dateLayout)
		sub = append(sub, l.T("checkout.expires", l.Date(v.ExpiresOn)))
	} else {
		sub = append(sub, l.T("cards.kind."+string(v.Kind)))
	}
	oc.Sub = strings.Join(sub, " · ")
	if v.HasBarcode() {
		oc.BarcodeFormat = string(v.BarcodeFormat)
		oc.BarcodeValue = secrets.Barcode()
		oc.Barcode = barcodeURL(v)
		oc.BarcodeAlt = l.T("checkout.barcode", l.T("barcode."+string(v.BarcodeFormat)))
		oc.Square = v.BarcodeFormat.Square()
	}
	return oc
}

// barcodeURL is the URL of a card's barcode in the offline copy, which a
// device keeps while the URL stays the same (js/snapshot.js). Its token
// changes with the card's codes, through the version, and never repeats
// for an id, through the card's creation time: SQLite gives a deleted
// card's id again, at version 1 again. Never derived from the codes.
func barcodeURL(v cardView) string {
	return "/cards/" + strconv.FormatInt(v.ID, 10) + "/barcode?v=" +
		strconv.FormatInt(v.CreatedAt.UnixNano(), 36) + "." + strconv.Itoa(v.Version)
}

// snapshotError logs why the snapshot failed and answers 500: the device
// keeps its previous one.
func (s *Server) snapshotError(w http.ResponseWriter, r *http.Request, err error) {
	slog.ErrorContext(r.Context(), "request failed", "route", r.Pattern, "error", err)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
