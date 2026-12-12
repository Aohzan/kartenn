package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/catalog"
)

// brandsPage is the Data of templates/brands.html: the offers page, by
// brand.
type brandsPage struct {
	Brands []brandOffers
	// Query is the search of the brands, empty for all.
	Query string
	// Today is the current day, for the age of the offers.
	Today time.Time
}

// brandOffers is a brand with its offers, best first.
type brandOffers struct {
	catalog.Brand
	Offers []catalog.Offer
}

// brandOffers returns the brands by name, each with its offers, best first.
func (s *Server) brandOffers(ctx context.Context) ([]brandOffers, error) {
	brands, err := s.opts.Catalog.Brands(ctx)
	if err != nil {
		return nil, err
	}
	offers, err := s.opts.Catalog.Offers(ctx, catalog.OfferFilter{})
	if err != nil {
		return nil, err
	}
	byBrand := map[int64][]catalog.Offer{}
	for _, o := range offers {
		byBrand[o.Brand.ID] = append(byBrand[o.Brand.ID], o)
	}
	list := make([]brandOffers, len(brands))
	for i, b := range brands {
		list[i] = brandOffers{Brand: b, Offers: byBrand[b.ID]}
	}
	return list, nil
}

// OffersData encodes the offers for js/offers.js, best first: for each,
// "provider:discount:fee:min:max" with amounts in cents, 0 for no bound,
// separated by spaces.
func (b brandOffers) OffersData() string {
	parts := make([]string, len(b.Offers))
	for i, o := range b.Offers {
		parts[i] = fmt.Sprintf("%d:%d:%d:%d:%d", o.ProviderID, o.Discount, o.Fee, o.MinAmount, o.MaxAmount)
	}
	return strings.Join(parts, " ")
}

// Best is the brand's best offer; the brand must have one.
func (b brandOffers) Best() catalog.Offer { return b.Offers[0] }

// Others are the brand's other offers.
func (b brandOffers) Others() []catalog.Offer { return b.Offers[1:] }

// offerAge is how long ago an offer was checked: in months from 30 days,
// else in days.
type offerAge struct {
	Days, Months int
}

// Age is how long ago an offer was checked.
func (p brandsPage) Age(o catalog.Offer) offerAge {
	days := max(0, int(p.Today.Sub(o.CheckedOn).Hours()/24))
	if days >= 30 {
		return offerAge{Days: days, Months: days / 30}
	}
	return offerAge{Days: days}
}

// brandPage is the Data of templates/brand.html.
type brandPage struct {
	Brand catalog.Brand
	// Use is what refers to the brand: it is deleted only without any.
	Use    catalog.BrandUse
	Offers []catalog.Offer
	// Error is the catalog key of a refused action: a logo, a deletion.
	Error string
	// MaxLogoSize and MaxLogoSide bound the logos.
	MaxLogoSize int64
	MaxLogoSide int
}

// brandFields are the values of the brand form, as typed.
type brandFields struct {
	Name, Color, BarcodeFormat, Version string
}

// brandFormPage is the Data of templates/brand_form.html.
type brandFormPage struct {
	// Brand is the brand edited, nil for a new one.
	Brand   *catalog.Brand
	Fields  brandFields
	Formats []barcode.Format
	// Errors are the catalog keys of the invalid fields, by field.
	Errors map[string]string
	// Conflict tells that the brand changed since the form was opened.
	Conflict bool
}

// brandClass is the class of the elements in a brand's color, which
// /brands.css defines.
func brandClass(id int64) string {
	return "brand-id-" + strconv.FormatInt(id, 10)
}

// monogram stands for a brand without a logo: the initials of its first
// words, or its first letters, "LM" for Leroy Merlin, "IKEA" for Ikea,
// "DEC" for Decathlon.
func monogram(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	var out []rune
	switch {
	case len(words) == 0:
		return ""
	case len(words) > 1:
		for _, w := range words[:min(3, len(words))] {
			out = append(out, []rune(w)[0])
		}
	default:
		out = []rune(words[0])
		if len(out) > 4 {
			out = out[:3]
		}
	}
	return strings.ToUpper(string(out))
}

// brandStyles serves GET /brands.css: the color of each brand, as the
// classes of brandClass. Pages cannot set it in a style attribute, which
// the CSP refuses.
func (s *Server) brandStyles(w http.ResponseWriter, r *http.Request) {
	brands, err := s.opts.Catalog.Brands(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var css bytes.Buffer
	for _, b := range brands {
		// Checked when written: never anything but "#rrggbb" in the CSS.
		if catalog.ValidColor(b.Color) {
			fmt.Fprintf(&css, ".%s { --brand: %s; --on-brand: %s; }\n", brandClass(b.ID), b.Color, b.OnColor())
		}
	}
	sum := sha256.Sum256(css.Bytes())
	h := w.Header()
	h.Set("Content-Type", "text/css; charset=utf-8")
	// Checked at every page, answered 304 while no color changes.
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(css.Bytes()))
}

// brands serves GET /brands, the offers page: every brand with its best
// offer, the best discounts first, or the brands whose name holds ?q=.
func (s *Server) brands(w http.ResponseWriter, r *http.Request) {
	brands, err := s.brandOffers(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page := brandsPage{Query: strings.TrimSpace(r.URL.Query().Get("q")), Today: s.today()}
	query := strings.ToLower(page.Query)
	for _, b := range brands {
		if strings.Contains(strings.ToLower(b.Name), query) {
			page.Brands = append(page.Brands, b)
		}
	}
	// The cheapest best offers first (catalog.CompareOffers), then the
	// brands without an offer, each group by name.
	slices.SortStableFunc(page.Brands, func(a, b brandOffers) int {
		switch {
		case len(a.Offers) == 0 || len(b.Offers) == 0:
			return cmp.Compare(len(b.Offers), len(a.Offers))
		default:
			return catalog.CompareOffers(a.Best(), b.Best(), 0)
		}
	})
	s.render(w, r, http.StatusOK, "brands", page)
}

// readBrand reads the brand of the {id} of the path, or answers the error.
func (s *Server) readBrand(w http.ResponseWriter, r *http.Request) (catalog.Brand, bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return catalog.Brand{}, false
	}
	b, err := s.opts.Catalog.Brand(r.Context(), id)
	if err != nil {
		s.catalogError(w, r, err)
		return catalog.Brand{}, false
	}
	return b, true
}

// brand serves GET /brands/{id}.
func (s *Server) brand(w http.ResponseWriter, r *http.Request) {
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	s.renderBrand(w, r, http.StatusOK, b, "")
}

func (s *Server) renderBrand(w http.ResponseWriter, r *http.Request, status int, b catalog.Brand, errKey string) {
	use, err := s.opts.Catalog.BrandUse(r.Context(), b.ID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	offers, err := s.opts.Catalog.Offers(r.Context(), catalog.OfferFilter{BrandID: b.ID})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, status, "brand", brandPage{Brand: b, Use: use, Offers: offers, Error: errKey,
		MaxLogoSize: catalog.MaxLogoSize, MaxLogoSide: catalog.MaxLogoSide})
}

// confirmPage is the Data of templates/confirm.html: the confirmation of
// a deletion.
type confirmPage struct {
	// Title and Text are catalog keys, Title formatted with Name.
	Title, Text, Name string
	// Action is the URL the form posts to, Back that of the cancel link.
	Action, Back string
	// Submit is the catalog key of the button.
	Submit string
	// Hidden are hidden fields of the form, by name.
	Hidden map[string]string
}

// newBrand serves GET /brands/new.
func (s *Server) newBrand(w http.ResponseWriter, r *http.Request) {
	s.renderBrandForm(w, r, http.StatusOK, brandFormPage{
		Fields: brandFields{Color: catalog.Palette[0], BarcodeFormat: string(barcode.None)},
	})
}

// createBrand serves POST /brands.
func (s *Server) createBrand(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	fields := readBrandFields(r)
	id, err := s.opts.Catalog.CreateBrand(ctx, user.ID, fields.input())
	if err != nil {
		s.brandFormError(w, r, nil, fields, err)
		return
	}
	slog.InfoContext(ctx, "brand created", "brand", id, "user", user.ID)
	redirect(w, r, brandPath(id))
}

// editBrand serves GET /brands/{id}/edit.
func (s *Server) editBrand(w http.ResponseWriter, r *http.Request) {
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	s.renderBrandForm(w, r, http.StatusOK, brandFormPage{Brand: &b, Fields: brandFields{
		Name: b.Name, Color: b.Color, BarcodeFormat: string(b.BarcodeFormat), Version: strconv.Itoa(b.Version),
	}})
}

// updateBrand serves POST /brands/{id}.
func (s *Server) updateBrand(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	fields := readBrandFields(r)
	// A missing version never matches: the store answers a conflict.
	version, _ := strconv.Atoi(fields.Version)
	in := fields.input()
	old, err := s.opts.Catalog.UpdateBrand(ctx, user.ID, b.ID, version, in)
	if err != nil {
		s.brandFormError(w, r, &b, fields, err)
		return
	}
	slog.InfoContext(ctx, "brand changed", "brand", b.ID, "user", user.ID,
		"name", change(old.Name, in.Name), "color", change(old.Color, in.Color),
		"barcode_format", change(old.BarcodeFormat, in.BarcodeFormat))
	redirect(w, r, brandPath(b.ID))
}

// brandFormError renders the brand form again with the errors of a
// refused change, or answers the error of the request.
func (s *Server) brandFormError(w http.ResponseWriter, r *http.Request, b *catalog.Brand, fields brandFields, err error) {
	page := brandFormPage{Brand: b, Fields: fields}
	status := http.StatusBadRequest
	var inv catalog.Invalid
	switch {
	case errors.As(err, &inv):
		page.Errors = invalidFields("brands.invalid.", inv, nil)
	case errors.Is(err, catalog.ErrConflict):
		page.Conflict = true
		status = http.StatusConflict
		// Saving again overwrites the other change, knowingly.
		if current, err := s.opts.Catalog.Brand(r.Context(), b.ID); err == nil {
			page.Fields.Version = strconv.Itoa(current.Version)
		}
	default:
		s.catalogError(w, r, err)
		return
	}
	s.renderBrandForm(w, r, status, page)
}

func (s *Server) renderBrandForm(w http.ResponseWriter, r *http.Request, status int, page brandFormPage) {
	page.Formats = barcode.Formats
	s.render(w, r, status, "brand_form", page)
}

// deleteBrand serves POST /brands/{id}/delete.
func (s *Server) deleteBrand(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	old, err := s.opts.Catalog.DeleteBrand(ctx, b.ID)
	switch {
	case errors.Is(err, catalog.ErrInUse):
		s.renderBrand(w, r, http.StatusConflict, b, "brands.in_use")
		return
	case err != nil:
		s.catalogError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "brand deleted", "brand", b.ID, "user", user.ID,
		"name", old.Name, "color", old.Color, "barcode_format", old.BarcodeFormat, "logo", old.HasLogo())
	redirect(w, r, "/brands")
}

// setLogo serves POST /brands/{id}/logo, a multipart form with the image
// in "file".
func (s *Server) setLogo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, catalog.MaxLogoSize+uploadOverhead)
	_, data, err := readUpload(r, catalog.MaxLogoSize)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		s.renderBrand(w, r, http.StatusRequestEntityTooLarge, b, "brands.invalid.logo.size")
		return
	case err != nil:
		s.renderBrand(w, r, http.StatusBadRequest, b, "brands.invalid.logo.empty")
		return
	}
	err = s.opts.Catalog.SetLogo(ctx, user.ID, b.ID, data)
	var inv catalog.Invalid
	switch {
	case errors.As(err, &inv):
		status := http.StatusBadRequest
		if inv["logo"] == "logo.size" {
			status = http.StatusRequestEntityTooLarge
		}
		s.renderBrand(w, r, status, b, "brands.invalid."+inv["logo"])
		return
	case err != nil:
		s.catalogError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "brand logo changed", "brand", b.ID, "user", user.ID,
		"logo", change(b.LogoType, http.DetectContentType(data)), "size", len(data))
	redirect(w, r, brandPath(b.ID))
}

// confirmDeleteLogo serves GET /brands/{id}/logo/delete.
func (s *Server) confirmDeleteLogo(w http.ResponseWriter, r *http.Request) {
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	if !b.HasLogo() {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.render(w, r, http.StatusOK, "confirm", confirmPage{
		Title: "brands.logo.delete.title", Text: "brands.logo.delete.text", Name: b.Name,
		Action: brandPath(b.ID) + "/logo/delete", Back: brandPath(b.ID), Submit: "brands.logo.delete",
	})
}

// deleteLogo serves POST /brands/{id}/logo/delete.
func (s *Server) deleteLogo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	b, ok := s.readBrand(w, r)
	if !ok {
		return
	}
	if err := s.opts.Catalog.DeleteLogo(ctx, user.ID, b.ID, 0); err != nil {
		s.catalogError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "brand logo removed", "brand", b.ID, "user", user.ID, "logo", change(b.LogoType, ""))
	redirect(w, r, brandPath(b.ID))
}

// change is the value of a log attribute that changed: "old -> new", or
// the value alone when it did not change.
func change[T comparable](before, after T) string {
	if before == after {
		return fmt.Sprint(after)
	}
	return fmt.Sprintf("%v -> %v", before, after)
}

// logo serves GET /brands/{id}/logo?v=<hash>: kept in the cache when the
// hash is the logo's (logoURL).
func (s *Server) logo(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	b, data, err := s.opts.Catalog.Logo(r.Context(), id)
	if err != nil {
		s.catalogError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", b.LogoType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	if r.URL.Query().Get("v") == b.LogoHash {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	// Opened in a tab, the image gets no script nor origin.
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = w.Write(data) // only fails when the client is gone
}

// catalogError answers a refused action on the catalog.
func (s *Server) catalogError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, catalog.ErrNotFound) {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	s.serverError(w, r, err)
}

// readBrandFields reads the brand form.
func readBrandFields(r *http.Request) brandFields {
	v := r.PostFormValue
	return brandFields{Name: v("name"), Color: v("color"), BarcodeFormat: v("barcode_format"), Version: v("version")}
}

func (f brandFields) input() catalog.BrandInput {
	return catalog.BrandInput{Name: f.Name, Color: f.Color, BarcodeFormat: barcode.Format(f.BarcodeFormat)}
}

func brandPath(id int64) string {
	return fmt.Sprintf("/brands/%d", id)
}

// logoURL is the URL of a brand's logo of a hash (naming.LogoHash): kept
// in the browsers' caches, a URL names one image only.
func logoURL(id int64, hash string) string {
	return fmt.Sprintf("/brands/%d/logo?v=%s", id, hash)
}
