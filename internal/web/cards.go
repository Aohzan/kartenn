package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/money"
	"github.com/Aohzan/kartenn/internal/wallet"
)

const (
	// expiresSoon is how many days before its expiry a card is flagged.
	expiresSoon = 30
	// dateLayout is the value of the date inputs.
	dateLayout = "2006-01-02"
)

// cardDeletePage is the error page of a member who may not delete a card.
var cardDeletePage = errorPage{http.StatusForbidden, "error.card_delete.title", "error.card_delete.text"}

// cardView is a card with what its pages compute for display.
type cardView struct {
	card.Card
	// Days counts the days left before the expiry, negative once expired.
	Days    int
	Expired bool
	// Soon tells that the card expires within expiresSoon days.
	Soon bool
}

// LogoURL is the URL of the logo of the card's brand, empty without one.
func (v cardView) LogoURL() string {
	if v.BrandLogo == "" {
		return ""
	}
	return logoURL(v.BrandID, v.BrandLogo)
}

// homePage is the Data of templates/home.html.
type homePage struct {
	Wallets []wallet.Wallet
	// Selected is the id of the wallet the cards are filtered on, 0 for all.
	Selected int64
	// Archived tells that the page lists the archived cards.
	Archived bool
	Cards    []cardView
	// Total is the value of the cards shown that are not expired, in cents.
	Total int64
	// Saved is what buying the cards of the wallets shown at a discount
	// saved, in cents, archived cards included.
	Saved int64
}

// cardPage is the Data of templates/card.html.
type cardPage struct {
	Card       cardView
	Duplicates []card.Card
	// Members counts the members of the card's wallet.
	Members int
	// Capped is the amount recorded by a spending above the balance, which
	// the page tells about.
	Capped int64
	// Transactions are the spending of a gift card, most recent first.
	Transactions []transactionView
	Attachments  []card.Attachment
	// FileError is the catalog key of a refused upload.
	FileError string
	// MaxFiles and MaxFileSize bound the attachments.
	MaxFiles, MaxFileSize int64
	// Secrets are the codes shown at the checkout, empty for a card
	// without codes.
	Secrets card.Secrets
	// Square tells whether the barcode is a matrix (QR, Data Matrix,
	// Aztec): it is drawn smaller than a linear one.
	Square bool
}

// transactionView is a spending with the avatar of who recorded it.
type transactionView struct {
	card.Transaction
	Avatar avatar
}

// cardFields are the values of the card form, as typed.
type cardFields struct {
	Wallet, Kind, Brand, Label, FaceValue, PricePaid, ExpiresOn string
	Number, PIN, BarcodeFormat, BarcodeValue, Notes, Version    string
	// Provider is the id of the provider the card was bought from, empty
	// when unknown.
	Provider string
}

// cardFormPage is the Data of templates/card_form.html.
type cardFormPage struct {
	// Card is the card edited, nil for a new one.
	Card    *card.Card
	Fields  cardFields
	Wallets []wallet.Wallet
	// Brands are the brands the brand field proposes, with their offers.
	Brands []brandOffers
	// Providers are those the card may have been bought from.
	Providers []catalog.Provider
	// Offers are the offers of the brand of the form, when known.
	Offers  []catalog.Offer
	Kinds   []card.Kind
	Formats []barcode.Format
	// Errors are the catalog keys of the invalid fields, by field.
	Errors map[string]string
	// Conflict tells that the card changed since the form was opened.
	Conflict bool
	// Enabled is false without KARTENN_ENCRYPTION_KEY: no card can be
	// created.
	Enabled bool
}

// cardDeletePageData is the Data of templates/card_delete.html.
type cardDeletePageData struct {
	Card cardView
}

// home serves GET /: the cards of every wallet, or of ?wallet=<id>, the
// archived ones with ?archived=1.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	q := r.URL.Query()
	page := homePage{Archived: q.Get("archived") == "1"}
	if raw := q.Get("wallet"); raw != "" {
		id, ok := parseID(raw)
		if !ok {
			s.renderError(w, r, http.StatusNotFound)
			return
		}
		page.Selected = id
	}
	wallets, err := s.opts.Wallets.List(ctx, user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page.Wallets = wallets
	if page.Selected != 0 && !containsWallet(wallets, page.Selected) {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	cards, err := s.opts.Cards.List(ctx, user.ID, card.Filter{WalletID: page.Selected, Archived: page.Archived})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, c := range cards {
		v := s.newCardView(c)
		if !v.Expired {
			page.Total += v.Value()
		}
		page.Cards = append(page.Cards, v)
	}
	if page.Saved, err = s.opts.Cards.Saved(ctx, user.ID, page.Selected); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "home", page)
}

// newCardView computes the color and the expiry of a card, in the time
// zone of the instance.
func (s *Server) newCardView(c card.Card) cardView {
	v := cardView{Card: c}
	if c.HasExpiry() {
		y, m, d := s.now().In(s.opts.TimeZone).Date()
		today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		v.Days = int(c.ExpiresOn.Sub(today).Hours() / 24)
		v.Expired = v.Days < 0
		v.Soon = !v.Expired && v.Days <= expiresSoon
	}
	return v
}

// newCard serves GET /cards/new: the form of a new card, in the wallet of
// ?wallet=<id>, of the kind of ?kind= and of the brand of ?brand=<id>,
// when given.
func (s *Server) newCard(w http.ResponseWriter, r *http.Request) {
	user := userFrom(r.Context())
	wallets, err := s.opts.Wallets.List(r.Context(), user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	fields := cardFields{Kind: string(card.Gift), BarcodeFormat: string(card.DefaultBarcode)}
	if k := card.Kind(r.URL.Query().Get("kind")); k.Valid() {
		fields.Kind = string(k)
	}
	if id, ok := parseID(r.URL.Query().Get("brand")); ok {
		b, err := s.opts.Catalog.Brand(r.Context(), id)
		if err != nil {
			s.catalogError(w, r, err)
			return
		}
		fields.Brand = b.Name
		if b.BarcodeFormat != barcode.None {
			fields.BarcodeFormat = string(b.BarcodeFormat)
		}
	}
	if id, ok := parseID(r.URL.Query().Get("wallet")); ok && containsWallet(wallets, id) {
		fields.Wallet = strconv.FormatInt(id, 10)
	} else if len(wallets) > 0 {
		fields.Wallet = strconv.FormatInt(wallets[0].ID, 10)
	}
	s.renderCardForm(w, r, http.StatusOK, cardFormPage{Fields: fields, Wallets: wallets})
}

// createCard serves POST /cards.
func (s *Server) createCard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	fields := readCardFields(r)
	in, errs := fields.input()
	var id int64
	err := errFields(errs)
	if err == nil {
		id, err = s.opts.Cards.Create(ctx, user.ID, in)
	}
	if err != nil {
		s.cardFormError(w, r, nil, fields, errs, err)
		return
	}
	slog.InfoContext(ctx, "card created", "card", id, "wallet", in.WalletID, "user", user.ID)
	redirect(w, r, cardPath(id))
}

// card serves GET /cards/{id}.
func (s *Server) card(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	s.renderCard(w, r, http.StatusOK, c, "")
}

// renderCard renders the page of a card, with the catalog key of a refused
// upload.
func (s *Server) renderCard(w http.ResponseWriter, r *http.Request, status int, c card.Card, fileError string) {
	ctx := r.Context()
	user := userFrom(ctx)
	page := cardPage{
		Card: s.newCardView(c), FileError: fileError, MaxFiles: card.MaxFiles, MaxFileSize: card.MaxFileSize,
		Square: c.BarcodeFormat.Square(),
	}
	var err error
	if c.HasNumber {
		if page.Duplicates, err = s.opts.Cards.Duplicates(ctx, user.ID, c.ID); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	wl, err := s.opts.Wallets.Get(ctx, user.ID, c.WalletID)
	if err != nil {
		s.cardError(w, r, err)
		return
	}
	page.Members = len(wl.Members)
	if c.Kind == card.Gift {
		list, err := s.opts.Cards.Transactions(ctx, user.ID, c.ID)
		if err != nil {
			s.cardError(w, r, err)
			return
		}
		l := s.locale(r)
		capped, _ := parseID(r.URL.Query().Get("capped"))
		for _, t := range list {
			if t.ID == capped {
				page.Capped = t.Amount
			}
			name := displayName(l, wallet.Person{Name: t.CreatedByName})
			page.Transactions = append(page.Transactions, transactionView{
				Transaction: t, Avatar: newAvatar(name, t.CreatedBy, t.CreatedBy == user.ID),
			})
		}
	}
	if page.Attachments, err = s.opts.Cards.Attachments(ctx, user.ID, c.ID); err != nil {
		s.cardError(w, r, err)
		return
	}
	if c.HasCodes() {
		if page.Secrets, err = s.opts.Cards.Secrets(ctx, user.ID, c.ID); err != nil {
			s.cardError(w, r, err)
			return
		}
		// The page shows the codes: who saw them, never the codes.
		slog.InfoContext(ctx, "card codes shown", "card", c.ID, "user", user.ID)
	}
	s.render(w, r, status, "card", page)
}

// checkoutRedirectAge is how long browsers keep the redirection of the
// former checkout screen: bounded, should the path serve again one day.
const checkoutRedirectAge = 30 * 24 * time.Hour

// checkout serves GET /cards/{id}/checkout, the former checkout screen:
// the card page shows the codes now, old links and bookmarks go there.
// The redirection holds nothing of a user: anyone gets it, then the card
// page checks the session and the membership.
func (s *Server) checkout(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "max-age="+strconv.Itoa(int(checkoutRedirectAge.Seconds())))
	http.Redirect(w, r, cardPath(id), http.StatusMovedPermanently)
}

// readCard reads the card of the {id} of the path, or answers the error.
func (s *Server) readCard(w http.ResponseWriter, r *http.Request) (card.Card, bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return card.Card{}, false
	}
	c, err := s.opts.Cards.Get(r.Context(), userFrom(r.Context()).ID, id)
	if err != nil {
		s.cardError(w, r, err)
		return card.Card{}, false
	}
	return c, true
}

// editCard serves GET /cards/{id}/edit.
func (s *Server) editCard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	secrets, err := s.opts.Cards.Secrets(ctx, user.ID, c.ID)
	if err != nil {
		s.cardError(w, r, err)
		return
	}
	// The form holds the codes: who saw them, never the codes.
	slog.InfoContext(ctx, "card codes shown", "card", c.ID, "user", user.ID)
	wallets, err := s.opts.Wallets.List(ctx, user.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderCardForm(w, r, http.StatusOK, cardFormPage{Card: &c, Fields: fieldsOf(c, secrets), Wallets: wallets})
}

// updateCard serves POST /cards/{id}.
func (s *Server) updateCard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	fields := readCardFields(r)
	fields.Kind = string(c.Kind)
	in, errs := fields.input()
	// A missing version never matches: the store answers a conflict.
	version, _ := strconv.Atoi(fields.Version)
	err := errFields(errs)
	if err == nil {
		err = s.opts.Cards.Update(ctx, user.ID, c.ID, version, in)
	}
	if err != nil {
		s.cardFormError(w, r, &c, fields, errs, err)
		return
	}
	slog.InfoContext(ctx, "card changed", "card", c.ID, "wallet", in.WalletID, "user", user.ID)
	redirect(w, r, cardPath(c.ID))
}

// cardFormError renders the card form again with the errors of a refused
// change, or answers the error of the request.
func (s *Server) cardFormError(w http.ResponseWriter, r *http.Request, c *card.Card, fields cardFields,
	errs map[string]string, err error,
) {
	var inv card.Invalid
	page := cardFormPage{Card: c, Fields: fields, Errors: errs}
	status := http.StatusBadRequest
	switch {
	case errors.As(err, &inv):
		if page.Errors == nil {
			page.Errors = map[string]string{}
		}
		for field, problem := range inv {
			page.Errors[field] = "cards.invalid." + problem
		}
	case errors.Is(err, card.ErrConflict):
		page.Conflict = true
		status = http.StatusConflict
		// Saving again overwrites the other change, knowingly.
		if current, err := s.opts.Cards.Get(r.Context(), userFrom(r.Context()).ID, c.ID); err == nil {
			page.Fields.Version = strconv.Itoa(current.Version)
		}
	case errors.Is(err, errInvalidFields):
	case errors.Is(err, card.ErrNoKey):
		status = http.StatusServiceUnavailable
	default:
		s.cardError(w, r, err)
		return
	}
	wallets, err := s.opts.Wallets.List(r.Context(), userFrom(r.Context()).ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page.Wallets = wallets
	s.renderCardForm(w, r, status, page)
}

func (s *Server) renderCardForm(w http.ResponseWriter, r *http.Request, status int, page cardFormPage) {
	page.Kinds, page.Formats, page.Enabled = card.Kinds, barcode.Formats, s.opts.Cards.Enabled()
	var err error
	if page.Brands, err = s.brandOffers(r.Context()); err != nil {
		s.serverError(w, r, err)
		return
	}
	if page.Providers, err = s.opts.Catalog.Providers(r.Context()); err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, b := range page.Brands {
		if strings.EqualFold(b.Name, strings.TrimSpace(page.Fields.Brand)) {
			page.Offers = b.Offers
		}
	}
	if page.Card != nil && !page.Card.CanDelete {
		// Only its creator and the owners move a card: offer its wallet only.
		page.Wallets = slices.DeleteFunc(page.Wallets, func(w wallet.Wallet) bool { return w.ID != page.Card.WalletID })
	}
	if !page.Enabled && page.Card == nil && status == http.StatusOK {
		status = http.StatusServiceUnavailable
	}
	s.render(w, r, status, "card_form", page)
}

// archiveCard serves POST /cards/{id}/archive.
func (s *Server) archiveCard(w http.ResponseWriter, r *http.Request) {
	s.setArchived(w, r, true)
}

// unarchiveCard serves POST /cards/{id}/unarchive.
func (s *Server) unarchiveCard(w http.ResponseWriter, r *http.Request) {
	s.setArchived(w, r, false)
}

func (s *Server) setArchived(w http.ResponseWriter, r *http.Request, archived bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Cards.SetArchived(r.Context(), user.ID, id, archived); err != nil {
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "card changed", "card", id, "user", user.ID, "action", r.Pattern)
	redirect(w, r, cardPath(id))
}

// confirmDeleteCard serves GET /cards/{id}/delete.
func (s *Server) confirmDeleteCard(w http.ResponseWriter, r *http.Request) {
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	if !c.CanDelete {
		s.renderErrorPage(w, r, cardDeletePage)
		return
	}
	s.render(w, r, http.StatusOK, "card_delete", cardDeletePageData{Card: s.newCardView(c)})
}

// deleteCard serves POST /cards/{id}/delete.
func (s *Server) deleteCard(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Cards.Delete(r.Context(), user.ID, id); err != nil {
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "card deleted", "card", id, "user", user.ID)
	redirect(w, r, "/")
}

// cardError answers a refused card action: 404 to a non-member, as for a
// card that does not exist.
func (s *Server) cardError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, card.ErrNotFound), errors.Is(err, wallet.ErrNotFound):
		s.renderError(w, r, http.StatusNotFound)
	case errors.Is(err, card.ErrNotAllowed):
		s.renderErrorPage(w, r, cardDeletePage)
	case errors.Is(err, card.ErrKind):
		// A request the pages of this card do not offer.
		s.renderError(w, r, http.StatusNotFound)
	case errors.Is(err, card.ErrArchived):
		s.renderErrorPage(w, r, cardArchivedPage)
	default:
		s.serverError(w, r, err)
	}
}

// readCardFields reads the card form.
func readCardFields(r *http.Request) cardFields {
	v := r.PostFormValue
	return cardFields{
		Wallet: v("wallet"), Kind: v("kind"), Brand: v("brand"), Label: v("label"),
		FaceValue: v("face_value"), PricePaid: v("price_paid"), ExpiresOn: v("expires_on"),
		Number: v("number"), PIN: v("pin"), BarcodeFormat: v("barcode_format"), BarcodeValue: v("barcode_value"),
		Notes: v("notes"), Version: v("version"), Provider: v("provider"),
	}
}

// fieldsOf fills the form with a card.
func fieldsOf(c card.Card, secrets card.Secrets) cardFields {
	f := cardFields{
		Wallet: strconv.FormatInt(c.WalletID, 10), Kind: string(c.Kind), Brand: c.Brand, Label: c.Label,
		Number: secrets.Number, PIN: secrets.PIN, BarcodeFormat: string(c.BarcodeFormat),
		BarcodeValue: secrets.BarcodeValue, Notes: c.Notes, Version: strconv.Itoa(c.Version),
	}
	if c.FaceValue > 0 {
		f.FaceValue = formatAmount(c.FaceValue)
	}
	if c.ProviderID != 0 {
		f.Provider = strconv.FormatInt(c.ProviderID, 10)
	}
	if c.PricePaid != nil {
		f.PricePaid = formatAmount(*c.PricePaid)
	}
	if c.HasExpiry() {
		f.ExpiresOn = c.ExpiresOn.Format(dateLayout)
	}
	return f
}

// errInvalidFields means that a field could not be parsed: its error is in
// the map of input.
var errInvalidFields = errors.New("invalid fields")

func errFields(errs map[string]string) error {
	if len(errs) > 0 {
		return errInvalidFields
	}
	return nil
}

// input parses the fields that are not text into a card.Input, and returns
// the catalog keys of those that do not parse.
func (f cardFields) input() (card.Input, map[string]string) {
	errs := map[string]string{}
	in := card.Input{
		Kind: card.Kind(f.Kind), Brand: f.Brand, Label: f.Label, Number: f.Number, PIN: f.PIN,
		BarcodeFormat: barcode.Format(f.BarcodeFormat), BarcodeValue: f.BarcodeValue, Notes: f.Notes,
	}
	var ok bool
	if in.WalletID, ok = parseID(f.Wallet); !ok {
		errs["wallet"] = "cards.invalid.wallet"
	}
	if in.Kind.HasValue() {
		if f.Provider != "" {
			if in.ProviderID, ok = parseID(f.Provider); !ok {
				errs["provider"] = "cards.invalid.provider"
			}
		}
		if strings.TrimSpace(f.FaceValue) != "" {
			if in.FaceValue, ok = money.Parse(f.FaceValue); !ok {
				errs["face_value"] = "cards.invalid.face_value"
			}
		}
		if strings.TrimSpace(f.PricePaid) != "" {
			paid, ok := money.Parse(f.PricePaid)
			if !ok {
				errs["price_paid"] = "cards.invalid.price_paid"
			}
			in.PricePaid = &paid
		}
		if d := strings.TrimSpace(f.ExpiresOn); d != "" {
			t, err := time.Parse(dateLayout, d)
			if err != nil {
				errs["expires_on"] = "cards.invalid.expires_on"
			}
			in.ExpiresOn = t
		}
	}
	return in, errs
}

// formatAmount formats cents for an input: "25" or "25.50".
func formatAmount(cents int64) string {
	if cents%100 == 0 {
		return strconv.FormatInt(cents/100, 10)
	}
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

func cardPath(id int64) string {
	return fmt.Sprintf("/cards/%d", id)
}

// groupCode splits a code in groups of 4 characters, for reading aloud:
// "1234 5678 9".
func groupCode(code string) string {
	r := []rune(code)
	var b strings.Builder
	for i := 0; i < len(r); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(string(r[i:min(i+4, len(r))]))
	}
	return b.String()
}
