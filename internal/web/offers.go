package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/money"
)

// providersPage is the Data of templates/providers.html.
type providersPage struct {
	Providers []catalog.Provider
}

// providerPage is the Data of templates/provider.html.
type providerPage struct {
	Provider catalog.Provider
	Offers   []catalog.Offer
	// Error is the catalog key of a refused deletion.
	Error string
}

// providerFields are the values of the provider form, as typed.
type providerFields struct {
	Name, URL, Fees, Limits, Version string
}

// providerFormPage is the Data of templates/provider_form.html.
type providerFormPage struct {
	// Provider is the provider edited, nil for a new one.
	Provider *catalog.Provider
	Fields   providerFields
	Errors   map[string]string
	Conflict bool
}

// offerFields are the values of the offer form, as typed. Back is the page
// the form returns to: "brand" or "provider".
type offerFields struct {
	Brand, Provider, Discount, Fee, MinAmount, MaxAmount, CheckedOn, Notes, Version, Back string
}

// offerFormPage is the Data of templates/offer_form.html.
type offerFormPage struct {
	// Offer is the offer edited, nil for a new one.
	Offer     *catalog.Offer
	Fields    offerFields
	Brands    []catalog.Brand
	Providers []catalog.Provider
	Errors    map[string]string
	Conflict  bool
}

// BackPath is the page the form returns to.
func (p offerFormPage) BackPath() string {
	if p.Fields.Back == "provider" && p.Fields.Provider != "" {
		return "/providers/" + p.Fields.Provider
	}
	if p.Fields.Brand != "" {
		return "/brands/" + p.Fields.Brand
	}
	return "/brands"
}

// invalidFields turns the problems of a catalog.Invalid into the catalog
// keys of the messages, under prefix.
func invalidFields(prefix string, inv catalog.Invalid, into map[string]string) map[string]string {
	if into == nil {
		into = map[string]string{}
	}
	for field, problem := range inv {
		into[field] = prefix + problem
	}
	return into
}

// providers serves GET /providers.
func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	providers, err := s.opts.Catalog.Providers(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "providers", providersPage{Providers: providers})
}

// readProvider reads the provider of the {id} of the path, or answers the
// error.
func (s *Server) readProvider(w http.ResponseWriter, r *http.Request) (catalog.Provider, bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return catalog.Provider{}, false
	}
	p, err := s.opts.Catalog.Provider(r.Context(), id)
	if err != nil {
		s.catalogError(w, r, err)
		return catalog.Provider{}, false
	}
	return p, true
}

// provider serves GET /providers/{id}.
func (s *Server) provider(w http.ResponseWriter, r *http.Request) {
	p, ok := s.readProvider(w, r)
	if !ok {
		return
	}
	s.renderProvider(w, r, http.StatusOK, p, "")
}

func (s *Server) renderProvider(w http.ResponseWriter, r *http.Request, status int, p catalog.Provider, errKey string) {
	offers, err := s.opts.Catalog.Offers(r.Context(), catalog.OfferFilter{ProviderID: p.ID})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, status, "provider", providerPage{Provider: p, Offers: offers, Error: errKey})
}

// newProvider serves GET /providers/new.
func (s *Server) newProvider(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "provider_form", providerFormPage{})
}

// createProvider serves POST /providers.
func (s *Server) createProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	fields := readProviderFields(r)
	id, err := s.opts.Catalog.CreateProvider(ctx, user.ID, fields.input())
	if err != nil {
		s.providerFormError(w, r, nil, fields, err)
		return
	}
	slog.InfoContext(ctx, "provider created", "provider", id, "user", user.ID)
	redirect(w, r, providerPath(id))
}

// editProvider serves GET /providers/{id}/edit.
func (s *Server) editProvider(w http.ResponseWriter, r *http.Request) {
	p, ok := s.readProvider(w, r)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, "provider_form", providerFormPage{Provider: &p, Fields: providerFields{
		Name: p.Name, URL: p.URL, Fees: p.Fees, Limits: p.Limits, Version: strconv.Itoa(p.Version),
	}})
}

// updateProvider serves POST /providers/{id}.
func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	p, ok := s.readProvider(w, r)
	if !ok {
		return
	}
	fields := readProviderFields(r)
	version, _ := strconv.Atoi(fields.Version)
	in := fields.input()
	old, err := s.opts.Catalog.UpdateProvider(ctx, user.ID, p.ID, version, in)
	if err != nil {
		s.providerFormError(w, r, &p, fields, err)
		return
	}
	slog.InfoContext(ctx, "provider changed", "provider", p.ID, "user", user.ID,
		"name", change(old.Name, in.Name), "url", change(old.URL, in.URL),
		"fees", change(old.Fees, in.Fees), "limits", change(old.Limits, in.Limits))
	redirect(w, r, providerPath(p.ID))
}

func (s *Server) providerFormError(w http.ResponseWriter, r *http.Request, p *catalog.Provider, fields providerFields, err error) {
	page := providerFormPage{Provider: p, Fields: fields}
	status := http.StatusBadRequest
	var inv catalog.Invalid
	switch {
	case errors.As(err, &inv):
		page.Errors = invalidFields("providers.invalid.", inv, nil)
	case errors.Is(err, catalog.ErrConflict):
		page.Conflict = true
		status = http.StatusConflict
		if current, err := s.opts.Catalog.Provider(r.Context(), p.ID); err == nil {
			page.Fields.Version = strconv.Itoa(current.Version)
		}
	default:
		s.catalogError(w, r, err)
		return
	}
	s.render(w, r, status, "provider_form", page)
}

// deleteProvider serves POST /providers/{id}/delete.
func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	p, ok := s.readProvider(w, r)
	if !ok {
		return
	}
	old, err := s.opts.Catalog.DeleteProvider(ctx, p.ID)
	switch {
	case errors.Is(err, catalog.ErrInUse):
		s.renderProvider(w, r, http.StatusConflict, p, "providers.in_use")
		return
	case err != nil:
		s.catalogError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "provider deleted", "provider", p.ID, "user", user.ID,
		"name", old.Name, "url", old.URL, "fees", old.Fees, "limits", old.Limits)
	redirect(w, r, "/providers")
}

func readProviderFields(r *http.Request) providerFields {
	v := r.PostFormValue
	return providerFields{Name: v("name"), URL: v("url"), Fees: v("fees"), Limits: v("limits"), Version: v("version")}
}

func (f providerFields) input() catalog.ProviderInput {
	return catalog.ProviderInput{Name: f.Name, URL: f.URL, Fees: f.Fees, Limits: f.Limits}
}

// newOffer serves GET /offers/new: the form of a new offer, on the brand
// of ?brand=<id> and of the provider of ?provider=<id> when given.
func (s *Server) newOffer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fields := offerFields{CheckedOn: s.today().Format(dateLayout), Back: "brand"}
	if id, ok := parseID(q.Get("brand")); ok {
		fields.Brand = strconv.FormatInt(id, 10)
	}
	if id, ok := parseID(q.Get("provider")); ok {
		fields.Provider = strconv.FormatInt(id, 10)
		if fields.Brand == "" {
			fields.Back = "provider"
		}
	}
	s.renderOfferForm(w, r, http.StatusOK, offerFormPage{Fields: fields})
}

// createOffer serves POST /offers.
func (s *Server) createOffer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	fields := readOfferFields(r)
	in, errs := fields.input()
	var id int64
	err := errFields(errs)
	if err == nil {
		id, err = s.opts.Catalog.CreateOffer(ctx, user.ID, in)
	}
	if err != nil {
		s.offerFormError(w, r, nil, fields, errs, err)
		return
	}
	slog.InfoContext(ctx, "offer created", "offer", id, "brand", in.BrandID, "provider", in.ProviderID, "user", user.ID)
	redirect(w, r, offerFormPage{Fields: fields}.BackPath())
}

// readOffer reads the offer of the {id} of the path, or answers the error.
func (s *Server) readOffer(w http.ResponseWriter, r *http.Request) (catalog.Offer, bool) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.renderError(w, r, http.StatusNotFound)
		return catalog.Offer{}, false
	}
	o, err := s.opts.Catalog.Offer(r.Context(), id)
	if err != nil {
		s.catalogError(w, r, err)
		return catalog.Offer{}, false
	}
	return o, true
}

// editOffer serves GET /offers/{id}/edit, which returns to the provider's
// page with ?from=provider, else to the brand's.
func (s *Server) editOffer(w http.ResponseWriter, r *http.Request) {
	o, ok := s.readOffer(w, r)
	if !ok {
		return
	}
	fields := offerFields{
		Brand: strconv.FormatInt(o.Brand.ID, 10), Provider: strconv.FormatInt(o.ProviderID, 10),
		Discount: formatPercent(o.Discount), CheckedOn: o.CheckedOn.Format(dateLayout), Notes: o.Notes,
		Version: strconv.Itoa(o.Version), Back: "brand",
	}
	if r.URL.Query().Get("from") == "provider" {
		fields.Back = "provider"
	}
	for _, a := range []struct {
		dst   *string
		cents int64
	}{{&fields.Fee, o.Fee}, {&fields.MinAmount, o.MinAmount}, {&fields.MaxAmount, o.MaxAmount}} {
		if a.cents > 0 {
			*a.dst = formatAmount(a.cents)
		}
	}
	s.renderOfferForm(w, r, http.StatusOK, offerFormPage{Offer: &o, Fields: fields})
}

// updateOffer serves POST /offers/{id}.
func (s *Server) updateOffer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	o, ok := s.readOffer(w, r)
	if !ok {
		return
	}
	fields := readOfferFields(r)
	in, errs := fields.input()
	version, _ := strconv.Atoi(fields.Version)
	err := errFields(errs)
	var old catalog.Offer
	if err == nil {
		old, err = s.opts.Catalog.UpdateOffer(ctx, user.ID, o.ID, version, in)
	}
	if err != nil {
		s.offerFormError(w, r, &o, fields, errs, err)
		return
	}
	slog.InfoContext(ctx, "offer changed", "offer", o.ID, "user", user.ID,
		"brand", change(old.Brand.ID, in.BrandID), "provider", change(old.ProviderID, in.ProviderID),
		"discount", change(old.Discount, in.Discount), "fee", change(old.Fee, in.Fee),
		"min_amount", change(old.MinAmount, in.MinAmount), "max_amount", change(old.MaxAmount, in.MaxAmount),
		"checked_on", change(old.CheckedOn.Format(dateLayout), in.CheckedOn.Format(dateLayout)),
		"notes", change(old.Notes, in.Notes))
	redirect(w, r, offerFormPage{Fields: fields}.BackPath())
}

func (s *Server) offerFormError(w http.ResponseWriter, r *http.Request, o *catalog.Offer, fields offerFields,
	errs map[string]string, err error,
) {
	page := offerFormPage{Offer: o, Fields: fields, Errors: errs}
	status := http.StatusBadRequest
	var inv catalog.Invalid
	switch {
	case errors.As(err, &inv):
		page.Errors = invalidFields("offers.invalid.", inv, page.Errors)
	case errors.Is(err, catalog.ErrConflict):
		page.Conflict = true
		status = http.StatusConflict
		if current, err := s.opts.Catalog.Offer(r.Context(), o.ID); err == nil {
			page.Fields.Version = strconv.Itoa(current.Version)
		}
	case errors.Is(err, errInvalidFields):
	default:
		s.catalogError(w, r, err)
		return
	}
	s.renderOfferForm(w, r, status, page)
}

func (s *Server) renderOfferForm(w http.ResponseWriter, r *http.Request, status int, page offerFormPage) {
	var err error
	if page.Brands, err = s.opts.Catalog.Brands(r.Context()); err != nil {
		s.serverError(w, r, err)
		return
	}
	if page.Providers, err = s.opts.Catalog.Providers(r.Context()); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.render(w, r, status, "offer_form", page)
}

// confirmDeleteOffer serves GET /offers/{id}/delete, ?from=provider when
// opened from the provider's page.
func (s *Server) confirmDeleteOffer(w http.ResponseWriter, r *http.Request) {
	o, ok := s.readOffer(w, r)
	if !ok {
		return
	}
	page := confirmPage{
		Title: "offers.delete.title", Text: "offers.delete.text", Name: o.ProviderName + " · " + o.Brand.Name,
		Action: fmt.Sprintf("/offers/%d/delete", o.ID), Back: fmt.Sprintf("/offers/%d/edit", o.ID), Submit: "offers.delete",
	}
	if r.URL.Query().Get("from") == "provider" {
		page.Hidden = map[string]string{"back": "provider"}
		page.Back += "?from=provider"
	}
	s.render(w, r, http.StatusOK, "confirm", page)
}

// deleteOffer serves POST /offers/{id}/delete.
func (s *Server) deleteOffer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	o, ok := s.readOffer(w, r)
	if !ok {
		return
	}
	old, err := s.opts.Catalog.DeleteOffer(ctx, o.ID)
	if err != nil {
		s.catalogError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "offer deleted", "offer", o.ID, "user", user.ID, "brand", old.Brand.ID,
		"provider", old.ProviderID, "discount", old.Discount, "fee", old.Fee, "min_amount", old.MinAmount,
		"max_amount", old.MaxAmount, "checked_on", old.CheckedOn.Format(dateLayout), "notes", old.Notes)
	back := brandPath(o.Brand.ID)
	if r.PostFormValue("back") == "provider" {
		back = providerPath(o.ProviderID)
	}
	redirect(w, r, back)
}

func readOfferFields(r *http.Request) offerFields {
	v := r.PostFormValue
	f := offerFields{
		Brand: v("brand"), Provider: v("provider"), Discount: v("discount"), Fee: v("fee"), MinAmount: v("min_amount"),
		MaxAmount: v("max_amount"), CheckedOn: v("checked_on"), Notes: v("notes"), Version: v("version"), Back: "brand",
	}
	if v("back") == "provider" {
		f.Back = "provider"
	}
	return f
}

// input parses the offer form, and returns the catalog keys of the fields
// that do not parse.
func (f offerFields) input() (catalog.OfferInput, map[string]string) {
	errs := map[string]string{}
	in := catalog.OfferInput{Notes: f.Notes}
	var ok bool
	if in.BrandID, ok = parseID(f.Brand); !ok {
		errs["brand"] = "offers.invalid.brand"
	}
	if in.ProviderID, ok = parseID(f.Provider); !ok {
		errs["provider"] = "offers.invalid.provider"
	}
	if in.Discount, ok = parsePercent(f.Discount); !ok {
		errs["discount"] = "offers.invalid.discount"
	}
	for _, a := range []struct {
		field, value string
		dst          *int64
	}{{"fee", f.Fee, &in.Fee}, {"min_amount", f.MinAmount, &in.MinAmount}, {"max_amount", f.MaxAmount, &in.MaxAmount}} {
		if strings.TrimSpace(a.value) == "" {
			continue
		}
		if *a.dst, ok = money.Parse(a.value); !ok {
			errs[a.field] = "offers.invalid." + a.field
		}
	}
	t, err := time.Parse(dateLayout, strings.TrimSpace(f.CheckedOn))
	if err != nil {
		errs["checked_on"] = "offers.invalid.checked_on"
	}
	in.CheckedOn = t
	return in, errs
}

// parsePercent parses a percentage with at most one decimal, such as "8",
// "7,5", "7.5 %", into thousandths.
func parsePercent(s string) (int64, bool) {
	s = strings.NewReplacer(" ", "", " ", "", " ", "", "%", "").Replace(s)
	whole, frac, _ := strings.Cut(strings.Replace(s, ",", ".", 1), ".")
	if whole == "" && frac == "" || len(frac) > 1 || len(whole) > 3 {
		return 0, false
	}
	for _, part := range []string{whole, frac} {
		for _, r := range part {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
	}
	units, _ := strconv.ParseInt("0"+whole, 10, 64)
	tenths, _ := strconv.ParseInt("0"+frac, 10, 64)
	return units*10 + tenths, true
}

// formatPercent formats thousandths for an input: "8" or "7.5".
func formatPercent(milli int64) string {
	if milli%10 == 0 {
		return strconv.FormatInt(milli/10, 10)
	}
	return fmt.Sprintf("%d.%d", milli/10, milli%10)
}

func providerPath(id int64) string {
	return fmt.Sprintf("/providers/%d", id)
}
