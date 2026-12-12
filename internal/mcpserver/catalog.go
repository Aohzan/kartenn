package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/money"
)

// sharedNote reminds the assistant that the catalog is the instance's.
const sharedNote = " The brands, providers and offers are shared by every user of the instance: change them only when the user asks."

type brandCreateInput struct {
	Name          string `json:"name" jsonschema:"the name of the shop or chain, 1 to 50 characters; unique, case and spaces ignored"`
	Color         string `json:"color,omitempty" jsonschema:"the background of its cards, as #rrggbb; picked from the name when left out"`
	BarcodeFormat string `json:"barcode_format,omitempty" jsonschema:"the barcode format its cards usually have; none when left out"`
}

type brandUpdateInput struct {
	BrandID       int64   `json:"brand_id" jsonschema:"the id of the brand (see list_brands)"`
	Version       *int    `json:"version,omitempty" jsonschema:"the version returned by the list tools or an earlier change; the change is refused when it changed since. The current version when left out"`
	Name          *string `json:"name,omitempty" jsonschema:"the new name, 1 to 50 characters; unchanged when left out"`
	Color         *string `json:"color,omitempty" jsonschema:"the new color, as #rrggbb; unchanged when left out"`
	BarcodeFormat *string `json:"barcode_format,omitempty" jsonschema:"the new usual barcode format; unchanged when left out"`
}

type providerCreateInput struct {
	Name   string `json:"name" jsonschema:"the name of the provider (works council, bank, reseller), 1 to 50 characters; unique, case and spaces ignored"`
	URL    string `json:"url,omitempty" jsonschema:"its site, an http or https URL of at most 200 characters"`
	Fees   string `json:"fees,omitempty" jsonschema:"its fees, as free text of at most 200 characters on one line"`
	Limits string `json:"limits,omitempty" jsonschema:"its limits (per order, per year...), as free text of at most 200 characters on one line"`
	// Details returns the fees and limits; those given are returned anyway.
	Details bool `json:"details,omitempty" jsonschema:"also return the fees and limits stored, free texts written by the users; those given here are returned anyway"`
}

type providerUpdateInput struct {
	ProviderID int64   `json:"provider_id" jsonschema:"the id of the provider (see list_providers)"`
	Version    *int    `json:"version,omitempty" jsonschema:"the version returned by the list tools or an earlier change; the change is refused when it changed since. The current version when left out"`
	Name       *string `json:"name,omitempty" jsonschema:"the new name, 1 to 50 characters; unchanged when left out"`
	URL        *string `json:"url,omitempty" jsonschema:"the new site; empty to remove it, unchanged when left out"`
	Fees       *string `json:"fees,omitempty" jsonschema:"the new fees; empty to remove them, unchanged when left out"`
	Limits     *string `json:"limits,omitempty" jsonschema:"the new limits; empty to remove them, unchanged when left out"`
	Details    bool    `json:"details,omitempty" jsonschema:"also return the fees and limits stored, free texts written by the users; those given here are returned anyway"`
}

type offerCreateInput struct {
	ProviderID int64  `json:"provider_id" jsonschema:"the provider of the offer (see list_providers)"`
	BrandID    int64  `json:"brand_id" jsonschema:"the brand of the cards it sells (see list_brands); a provider has one offer per brand"`
	Discount   string `json:"discount" jsonschema:"the discount on the face value, in percent with at most one decimal: 7.5; at most 99.9"`
	Fee        string `json:"fee,omitempty" jsonschema:"the fee added to the price of each card, in euros: 0.50; none when left out"`
	MinAmount  string `json:"min_amount,omitempty" jsonschema:"the lowest face value sold, in euros; no bound when left out"`
	MaxAmount  string `json:"max_amount,omitempty" jsonschema:"the highest face value sold, in euros; no bound when left out"`
	CheckedOn  string `json:"checked_on,omitempty" jsonschema:"the day the offer was checked (YYYY-MM-DD), at most tomorrow; today when left out"`
	Notes      string `json:"notes,omitempty" jsonschema:"conditions of the offer, at most 200 characters on one line"`
	ShowNotes  bool   `json:"show_notes,omitempty" jsonschema:"also return the notes stored, free text written by the users; the notes given here are returned anyway"`
}

type offerUpdateInput struct {
	OfferID    int64   `json:"offer_id" jsonschema:"the id of the offer (see list_offers)"`
	Version    *int    `json:"version,omitempty" jsonschema:"the version returned by the list tools or an earlier change; the change is refused when it changed since. The current version when left out"`
	ProviderID *int64  `json:"provider_id,omitempty" jsonschema:"the new provider; unchanged when left out"`
	BrandID    *int64  `json:"brand_id,omitempty" jsonschema:"the new brand; unchanged when left out"`
	Discount   *string `json:"discount,omitempty" jsonschema:"the new discount, in percent: 7.5; unchanged when left out"`
	Fee        *string `json:"fee,omitempty" jsonschema:"the new fee per card, in euros; empty or 0 for none, unchanged when left out"`
	MinAmount  *string `json:"min_amount,omitempty" jsonschema:"the new lowest face value, in euros; empty or 0 for no bound, unchanged when left out"`
	MaxAmount  *string `json:"max_amount,omitempty" jsonschema:"the new highest face value, in euros; empty or 0 for no bound, unchanged when left out"`
	CheckedOn  *string `json:"checked_on,omitempty" jsonschema:"the new day the offer was checked (YYYY-MM-DD), at most tomorrow; unchanged when left out"`
	Notes      *string `json:"notes,omitempty" jsonschema:"the new notes; empty to remove them, unchanged when left out"`
	ShowNotes  bool    `json:"show_notes,omitempty" jsonschema:"also return the notes stored, free text written by the users; the notes given here are returned anyway"`
}

type brandLogoInput struct {
	BrandID int64 `json:"brand_id" jsonschema:"the id of the brand (see list_brands)"`
}

type logoRemoveInput struct {
	BrandID int64 `json:"brand_id" jsonschema:"the id of the brand (see list_brands)"`
	Confirm bool  `json:"confirm,omitempty" jsonschema:"true to remove the logo; without it, only describe what would happen"`
	Version *int  `json:"version,omitempty" jsonschema:"with confirm, the version of the brand the description returned; nothing is removed when the brand changed since"`
}

type offerDeleteInput struct {
	OfferID   int64 `json:"offer_id" jsonschema:"the id of the offer (see list_offers)"`
	Confirm   bool  `json:"confirm,omitempty" jsonschema:"true to delete; without it, only describe what would happen"`
	Version   *int  `json:"version,omitempty" jsonschema:"with confirm, the version of the offer the description returned; nothing is deleted when the offer changed since"`
	ShowNotes bool  `json:"show_notes,omitempty" jsonschema:"also return the notes of the offer, free text written by the users"`
}

func (s *Server) addCatalogTools() {
	brandSchema := func(sc *jsonschema.Schema) {
		sc.Properties["color"].Pattern = "^#[0-9a-fA-F]{6}$"
		sc.Properties["barcode_format"].Enum = formats()
	}
	addTool(s, toolDef{
		name: "create_brand", title: "Create a brand", write: true, userTexts: true,
		description: "Add a brand (a shop or chain the cards are spent at), with the color of its cards and the barcode format they usually have. " +
			"Not needed before create_card, which creates a missing brand. Returns the brand." + sharedNote,
		schema: brandSchema,
	}, s.createBrand)
	addTool(s, toolDef{
		name: "update_brand", title: "Update a brand", write: true, userTexts: true,
		description: "Change the name, color or usual barcode format of a brand: only the fields given. Returns the brand." + sharedNote,
		schema:      brandSchema,
	}, s.updateBrand)
	addTool(s, toolDef{
		name: "prepare_brand_logo_upload", title: "Prepare a brand logo upload", write: true,
		description: "Get a single-use URL, valid 15 minutes, to set the logo of a brand, so that the image never goes through the assistant. " +
			"Post the image there as the multipart field file, for instance with the curl command returned: a PNG or JPEG of at most 256 KB and 1024 pixels per side. It replaces the brand's logo." + sharedNote,
	}, s.prepareLogoUpload)
	addTool(s, toolDef{
		name: "remove_brand_logo", title: "Remove a brand logo", write: true, destructive: true, userTexts: true,
		description: "Remove the logo of a brand: its cards show its initials instead. " +
			"Without confirm, only describes the brand: show it to the user, and call again with confirm=true once they agree." + sharedNote,
	}, s.removeLogo)
	addTool(s, toolDef{
		name: "create_provider", title: "Create a provider", write: true, userTexts: true,
		description: "Add a provider the cards are bought from at a discount (works council, bank, reseller), with its site, fees and limits. Returns the provider." + sharedNote,
		schema:      func(sc *jsonschema.Schema) { sc.Properties["url"].Format = "uri" },
	}, s.createProvider)
	addTool(s, toolDef{
		name: "update_provider", title: "Update a provider", write: true, userTexts: true,
		description: "Change the name, site, fees or limits of a provider: only the fields given. Returns the provider." + sharedNote,
	}, s.updateProvider)
	offerSchema := func(sc *jsonschema.Schema) { sc.Properties["checked_on"].Format = "date" }
	addTool(s, toolDef{
		name: "create_offer", title: "Create an offer", write: true, userTexts: true,
		description: "Record the discount of a provider on the cards of a brand, as the user read it on the provider's site: discount in percent, fee per card, face values sold, the day it was checked. " +
			"A provider has one offer per brand: update_offer changes it. Returns the offer." + sharedNote,
		schema: offerSchema,
	}, s.createOffer)
	addTool(s, toolDef{
		name: "update_offer", title: "Update an offer", write: true, userTexts: true,
		description: "Change an offer: only the fields given. Give checked_on when the user checked the offer again. Returns the offer." + sharedNote,
		schema:      offerSchema,
	}, s.updateOffer)
	addTool(s, toolDef{
		name: "delete_offer", title: "Delete an offer", write: true, destructive: true, userTexts: true,
		description: "Delete an offer the provider no longer makes. " +
			"Without confirm, only describes the offer: show it to the user, and call again with confirm=true once they agree." + sharedNote,
	}, s.deleteOffer)
}

// catalogError turns the errors of the catalog store on a brand, provider
// or offer into errors for the assistant; given is the version of the
// call, nil when it gave none.
func catalogError(err error, what string, given *int) error {
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return errorf("%s not found: list_%ss gives them", what, what)
	case errors.Is(err, catalog.ErrConflict) && given != nil:
		return errorf("the %s changed since the version given: read it again with list_%ss", what, what)
	case errors.Is(err, catalog.ErrConflict):
		return errorf("the %s changed meanwhile: call again", what)
	}
	return err
}

// version is the version a change applies to: the one given, else the
// current one. A version below 1 given is never a row's: -1, as 0 means
// any version to the deletions of the store.
func version(given *int, current int) int {
	switch {
	case given == nil:
		return current
	case *given < 1:
		return -1
	}
	return *given
}

// change describes a field in the log of a change: its value, or its old
// and new values, as the web layer logs them.
func change[T comparable](before, after T) string {
	if before == after {
		return fmt.Sprint(after)
	}
	return fmt.Sprintf("%v -> %v", before, after)
}

func (s *Server) createBrand(ctx context.Context, c *call, in brandCreateInput) (any, error) {
	color := in.Color
	if strings.TrimSpace(color) == "" {
		color = catalog.DefaultColor(in.Name)
	}
	id, err := s.opts.Catalog.CreateBrand(ctx, c.key.UserID, catalog.BrandInput{
		Name: in.Name, Color: color, BarcodeFormat: barcode.Format(in.BarcodeFormat),
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "brand created", "brand", id, "user", c.key.UserID, "key", c.key.ID)
	b, err := s.opts.Catalog.Brand(ctx, id)
	if err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	return map[string]any{"brand": toBrandJSON(b)}, nil
}

func (s *Server) updateBrand(ctx context.Context, c *call, in brandUpdateInput) (any, error) {
	cur, err := s.opts.Catalog.Brand(ctx, in.BrandID)
	if err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	input := catalog.BrandInput{Name: cur.Name, Color: cur.Color, BarcodeFormat: cur.BarcodeFormat}
	if in.Name != nil {
		input.Name = *in.Name
	}
	if in.Color != nil {
		input.Color = *in.Color
	}
	if in.BarcodeFormat != nil {
		input.BarcodeFormat = barcode.Format(*in.BarcodeFormat)
	}
	old, err := s.opts.Catalog.UpdateBrand(ctx, c.key.UserID, cur.ID, version(in.Version, cur.Version), input)
	if err != nil {
		return nil, catalogError(err, "brand", in.Version)
	}
	b, err := s.opts.Catalog.Brand(ctx, cur.ID)
	if err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	slog.InfoContext(ctx, "brand changed", "brand", b.ID, "user", c.key.UserID, "key", c.key.ID,
		"name", change(old.Name, b.Name), "color", change(old.Color, b.Color),
		"barcode_format", change(old.BarcodeFormat, b.BarcodeFormat))
	return map[string]any{"brand": toBrandJSON(b)}, nil
}

func (s *Server) prepareLogoUpload(ctx context.Context, c *call, in brandLogoInput) (any, error) {
	b, err := s.opts.Catalog.Brand(ctx, in.BrandID)
	if err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	token, expires, err := s.opts.Keys.PrepareLogoUpload(ctx, c.key.ID, b.ID)
	if err != nil {
		return nil, err
	}
	target := s.opts.BaseURL.JoinPath(UploadPath + token).String()
	return map[string]any{
		"brand_id":   b.ID,
		"url":        target,
		"method":     "POST",
		"field":      "file",
		"expires_at": expires.UTC().Format("2006-01-02T15:04:05Z"),
		"max_bytes":  catalog.MaxLogoSize,
		"max_side":   catalog.MaxLogoSide,
		"types":      catalog.LogoTypes,
		"curl":       "curl -F 'file=@<path of the image>' " + target,
		"message":    "Run the curl command with the path of the image: the URL works once, within 15 minutes.",
	}, nil
}

func (s *Server) removeLogo(ctx context.Context, c *call, in logoRemoveInput) (any, error) {
	b, err := s.opts.Catalog.Brand(ctx, in.BrandID)
	if err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	if !in.Confirm {
		c.outcome = apikey.Preview
	}
	if !b.HasLogo() {
		return map[string]any{"removed": false, "brand": toBrandJSON(b), "message": "Nothing was done: the brand has no logo."}, nil
	}
	if !in.Confirm {
		return map[string]any{
			"removed": false,
			"brand":   toBrandJSON(b),
			"message": "Nothing was done. The logo of this brand would be removed for every user of the instance: show it to the user, and call again with confirm=true and the version of the brand once they agree.",
		}, nil
	}
	if err := s.opts.Catalog.DeleteLogo(ctx, c.key.UserID, b.ID, version(in.Version, b.Version)); err != nil {
		return nil, catalogError(err, "brand", in.Version)
	}
	slog.InfoContext(ctx, "brand logo removed", "brand", b.ID, "user", c.key.UserID, "key", c.key.ID, "logo", change(b.LogoType, ""))
	if b, err = s.opts.Catalog.Brand(ctx, b.ID); err != nil {
		return nil, catalogError(err, "brand", nil)
	}
	return map[string]any{"removed": true, "brand": toBrandJSON(b)}, nil
}

func (s *Server) createProvider(ctx context.Context, c *call, in providerCreateInput) (any, error) {
	id, err := s.opts.Catalog.CreateProvider(ctx, c.key.UserID, catalog.ProviderInput{
		Name: in.Name, URL: in.URL, Fees: in.Fees, Limits: in.Limits,
	})
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "provider created", "provider", id, "user", c.key.UserID, "key", c.key.ID)
	p, err := s.opts.Catalog.Provider(ctx, id)
	if err != nil {
		return nil, catalogError(err, "provider", nil)
	}
	return map[string]any{"provider": providerResult(p, in.Details, in.Fees != "", in.Limits != "")}, nil
}

// providerResult is a provider as the changes return it: its fees and
// limits only when asked for, or when the call set them.
func providerResult(p catalog.Provider, details, fees, limits bool) providerJSON {
	out := toProviderJSON(p, true)
	if !details && !fees {
		out.Fees = ""
	}
	if !details && !limits {
		out.Limits = ""
	}
	return out
}

func (s *Server) updateProvider(ctx context.Context, c *call, in providerUpdateInput) (any, error) {
	cur, err := s.opts.Catalog.Provider(ctx, in.ProviderID)
	if err != nil {
		return nil, catalogError(err, "provider", nil)
	}
	input := catalog.ProviderInput{Name: cur.Name, URL: cur.URL, Fees: cur.Fees, Limits: cur.Limits}
	for _, f := range []struct {
		given *string
		dst   *string
	}{{in.Name, &input.Name}, {in.URL, &input.URL}, {in.Fees, &input.Fees}, {in.Limits, &input.Limits}} {
		if f.given != nil {
			*f.dst = *f.given
		}
	}
	old, err := s.opts.Catalog.UpdateProvider(ctx, c.key.UserID, cur.ID, version(in.Version, cur.Version), input)
	if err != nil {
		return nil, catalogError(err, "provider", in.Version)
	}
	p, err := s.opts.Catalog.Provider(ctx, cur.ID)
	if err != nil {
		return nil, catalogError(err, "provider", nil)
	}
	slog.InfoContext(ctx, "provider changed", "provider", p.ID, "user", c.key.UserID, "key", c.key.ID,
		"name", change(old.Name, p.Name), "url", change(old.URL, p.URL),
		"fees", change(old.Fees, p.Fees), "limits", change(old.Limits, p.Limits))
	return map[string]any{"provider": providerResult(p, in.Details, in.Fees != nil, in.Limits != nil)}, nil
}

// parseDiscount parses the discount of an offer, in percent, into
// thousandths.
func parseDiscount(s string) (int64, error) {
	v, ok := money.ParsePercent(s)
	if !ok {
		return 0, toolError("invalid arguments: discount must be a percentage with at most one decimal, such as 7.5")
	}
	return v, nil
}

// parseOptionalAmount parses an amount in euros of an offer, 0 when empty.
func parseOptionalAmount(field, s string) (int64, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	v, ok := money.Parse(s)
	if !ok {
		return 0, errorf("invalid arguments: %s must be an amount in euros, such as 1.50", field)
	}
	return v, nil
}

func (s *Server) createOffer(ctx context.Context, c *call, in offerCreateInput) (any, error) {
	input := catalog.OfferInput{ProviderID: in.ProviderID, BrandID: in.BrandID, Notes: in.Notes, CheckedOn: s.today()}
	var err error
	if input.Discount, err = parseDiscount(in.Discount); err != nil {
		return nil, err
	}
	for _, a := range []struct {
		field, value string
		dst          *int64
	}{{"fee", in.Fee, &input.Fee}, {"min_amount", in.MinAmount, &input.MinAmount}, {"max_amount", in.MaxAmount, &input.MaxAmount}} {
		if *a.dst, err = parseOptionalAmount(a.field, a.value); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(in.CheckedOn) != "" {
		if input.CheckedOn, err = parseDay("checked_on", in.CheckedOn); err != nil {
			return nil, err
		}
	}
	id, err := s.opts.Catalog.CreateOffer(ctx, c.key.UserID, input)
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "offer created", "offer", id, "brand", input.BrandID, "provider", input.ProviderID,
		"user", c.key.UserID, "key", c.key.ID)
	o, err := s.opts.Catalog.Offer(ctx, id)
	if err != nil {
		return nil, catalogError(err, "offer", nil)
	}
	return map[string]any{"offer": offerResult(o, in.ShowNotes || in.Notes != "")}, nil
}

// offerResult is an offer as the changes return it: its notes only when
// asked for, or when the call set them.
func offerResult(o catalog.Offer, notes bool) offerJSON {
	out := toOfferJSON(o)
	if !notes {
		out.Notes = ""
	}
	return out
}

func (s *Server) updateOffer(ctx context.Context, c *call, in offerUpdateInput) (any, error) {
	cur, err := s.opts.Catalog.Offer(ctx, in.OfferID)
	if err != nil {
		return nil, catalogError(err, "offer", nil)
	}
	input := catalog.OfferInput{
		ProviderID: cur.ProviderID, BrandID: cur.Brand.ID, Discount: cur.Discount, Fee: cur.Fee,
		MinAmount: cur.MinAmount, MaxAmount: cur.MaxAmount, Notes: cur.Notes, CheckedOn: cur.CheckedOn,
	}
	if in.ProviderID != nil {
		input.ProviderID = *in.ProviderID
	}
	if in.BrandID != nil {
		input.BrandID = *in.BrandID
	}
	if in.Discount != nil {
		if input.Discount, err = parseDiscount(*in.Discount); err != nil {
			return nil, err
		}
	}
	for _, a := range []struct {
		field string
		value *string
		dst   *int64
	}{{"fee", in.Fee, &input.Fee}, {"min_amount", in.MinAmount, &input.MinAmount}, {"max_amount", in.MaxAmount, &input.MaxAmount}} {
		if a.value == nil {
			continue
		}
		if *a.dst, err = parseOptionalAmount(a.field, *a.value); err != nil {
			return nil, err
		}
	}
	if in.CheckedOn != nil {
		if input.CheckedOn, err = parseDay("checked_on", *in.CheckedOn); err != nil {
			return nil, err
		}
	}
	if in.Notes != nil {
		input.Notes = *in.Notes
	}
	old, err := s.opts.Catalog.UpdateOffer(ctx, c.key.UserID, cur.ID, version(in.Version, cur.Version), input)
	if err != nil {
		return nil, catalogError(err, "offer", in.Version)
	}
	o, err := s.opts.Catalog.Offer(ctx, cur.ID)
	if err != nil {
		return nil, catalogError(err, "offer", nil)
	}
	slog.InfoContext(ctx, "offer changed", "offer", o.ID, "user", c.key.UserID, "key", c.key.ID,
		"brand", change(old.Brand.ID, o.Brand.ID), "provider", change(old.ProviderID, o.ProviderID),
		"discount", change(old.Discount, o.Discount), "fee", change(old.Fee, o.Fee),
		"min_amount", change(old.MinAmount, o.MinAmount), "max_amount", change(old.MaxAmount, o.MaxAmount),
		"checked_on", change(day(old.CheckedOn), day(o.CheckedOn)), "notes", change(old.Notes, o.Notes))
	return map[string]any{"offer": offerResult(o, in.ShowNotes || in.Notes != nil)}, nil
}

func (s *Server) deleteOffer(ctx context.Context, c *call, in offerDeleteInput) (any, error) {
	o, err := s.opts.Catalog.Offer(ctx, in.OfferID)
	if err != nil {
		return nil, catalogError(err, "offer", nil)
	}
	if !in.Confirm {
		c.outcome = apikey.Preview
		return map[string]any{
			"deleted": false,
			"offer":   offerResult(o, in.ShowNotes),
			"message": "Nothing was done. This offer would be deleted for every user of the instance: show it to the user, and call again with confirm=true and the version of the offer once they agree.",
		}, nil
	}
	old, err := s.opts.Catalog.DeleteOffer(ctx, o.ID, version(in.Version, o.Version))
	if err != nil {
		return nil, catalogError(err, "offer", in.Version)
	}
	slog.InfoContext(ctx, "offer deleted", "offer", old.ID, "user", c.key.UserID, "key", c.key.ID, "brand", old.Brand.ID,
		"provider", old.ProviderID, "discount", old.Discount, "fee", old.Fee, "min_amount", old.MinAmount,
		"max_amount", old.MaxAmount, "checked_on", day(old.CheckedOn), "notes", old.Notes)
	return map[string]any{"deleted": true, "offer": offerResult(old, in.ShowNotes)}, nil
}

// catalogProblems explain the problems of a catalog.Invalid, by field.
var catalogProblems = map[string]string{
	"name":              "name: 1 to 50 characters on one line",
	"name.taken":        "name: another one has this name already, case and spaces ignored",
	"color":             "color: a color as #rrggbb",
	"barcode_format":    "barcode_format: unknown format",
	"url":               "url: an http or https URL of at most 200 characters",
	"fees":              "fees: at most 200 characters on one line",
	"limits":            "limits: at most 200 characters on one line",
	"provider":          "provider_id: not a provider of the instance (see list_providers)",
	"provider.exists":   "provider_id: the provider has an offer on this brand already (see list_offers): change it with update_offer",
	"brand":             "brand_id: not a brand of the instance (see list_brands)",
	"discount":          "discount: between 0 and 99.9",
	"fee":               "fee: at most 1000000",
	"min_amount":        "min_amount: at most 1000000",
	"max_amount":        "max_amount: at most 1000000",
	"max_amount.min":    "max_amount: below min_amount",
	"checked_on":        "checked_on: a day between 2000 and 9999, as 2026-12-01",
	"checked_on.future": "checked_on: at most tomorrow",
	"notes":             "notes: at most 200 characters on one line",
	"logo.empty":        "file: empty",
	"logo.size":         "file: larger than 256 KB",
	"logo.type":         "file: a PNG or JPEG image only",
	"logo.dimensions":   "file: at most 1024 pixels wide and high",
	"logo.damaged":      "file: the image does not decode",
}

// catalogFields orders the fields of a catalog.Invalid.
var catalogFields = []string{
	"name", "color", "barcode_format", "url", "fees", "limits", "provider", "brand",
	"discount", "fee", "min_amount", "max_amount", "checked_on", "notes", "logo",
}

// catalogInvalidText lists the problems of a catalog.Invalid, in a stable
// order.
func catalogInvalidText(inv catalog.Invalid) string {
	var parts []string
	for _, f := range catalogFields {
		if p, ok := inv[f]; ok {
			if text, ok := catalogProblems[p]; ok {
				parts = append(parts, text)
			} else {
				parts = append(parts, f+": invalid")
			}
		}
	}
	if len(parts) == 0 {
		return "invalid arguments"
	}
	return "invalid arguments: " + strings.Join(parts, "; ")
}
