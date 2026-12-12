package catalog

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Generic examples: no real provider's terms.
func (f *fixture) provider(name string) int64 {
	f.t.Helper()
	id, err := f.store.CreateProvider(f.t.Context(), f.user, ProviderInput{
		Name: name, URL: "https://cards.example.org", Fees: "No fees", Limits: "1000 € a year",
	})
	if err != nil {
		f.t.Fatalf("create provider %s: %v", name, err)
	}
	return id
}

func (f *fixture) offer(provider, brand, discount int64) int64 {
	f.t.Helper()
	id, err := f.store.CreateOffer(f.t.Context(), f.user, OfferInput{
		ProviderID: provider, BrandID: brand, Discount: discount, CheckedOn: f.now,
	})
	if err != nil {
		f.t.Fatalf("create offer: %v", err)
	}
	return id
}

func TestProviders(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.provider("Card Shop")
	p, err := f.store.Provider(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Card Shop" || p.URL != "https://cards.example.org" || p.Fees != "No fees" || p.Limits != "1000 € a year" ||
		p.Offers != 0 || p.Version != 1 {
		t.Errorf("provider = %+v", p)
	}
	var inv Invalid
	if _, err := f.store.CreateProvider(ctx, f.user, ProviderInput{Name: "CARD SHOP"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("taken name: %v", err)
	}
	for name, in := range map[string]ProviderInput{
		"no name":    {},
		"javascript": {Name: "X", URL: "javascript:alert(1)"},
		"no host":    {Name: "X", URL: "https://"},
		"user":       {Name: "X", URL: "https://me:secret@example.org"}, //nolint:gosec // G101: made-up credentials
		"long fees":  {Name: "X", Fees: strings.Repeat("a", MaxTerms+1)},
		"multiline":  {Name: "X", Limits: "a\nb"},
	} {
		if _, err := f.store.CreateProvider(ctx, f.user, in); !errors.As(err, &inv) {
			t.Errorf("%s: %v, want Invalid", name, err)
		}
	}
	if _, err := f.store.UpdateProvider(ctx, f.user, id, 1, ProviderInput{Name: "Card Shop", URL: "http://shop.example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateProvider(ctx, f.user, id, 1, ProviderInput{Name: "Card Shop"}); !errors.Is(err, ErrConflict) {
		t.Errorf("old version: %v, want ErrConflict", err)
	}
	brand := f.brand("Ikea")
	offer := f.offer(id, brand, 80)
	if p, err = f.store.Provider(ctx, id); err != nil || p.Offers != 1 || p.URL != "http://shop.example.org" || p.Fees != "" {
		t.Errorf("provider = %+v (%v)", p, err)
	}
	// A provider or a brand with offers stays.
	if _, err := f.store.DeleteProvider(ctx, id); !errors.Is(err, ErrInUse) {
		t.Errorf("delete a provider with offers: %v", err)
	}
	if _, err := f.store.DeleteBrand(ctx, brand); !errors.Is(err, ErrInUse) {
		t.Errorf("delete a brand with offers: %v", err)
	}
	if _, err := f.store.DeleteOffer(ctx, offer, 2); !errors.Is(err, ErrConflict) {
		t.Errorf("delete at another version: %v, want ErrConflict", err)
	}
	if _, err := f.store.DeleteOffer(ctx, offer, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DeleteOffer(ctx, offer, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete again: %v", err)
	}
	if _, err := f.store.DeleteProvider(ctx, id); err != nil {
		t.Errorf("delete a provider without offers: %v", err)
	}
	if list, err := f.store.Providers(ctx); err != nil || len(list) != 0 {
		t.Errorf("providers = %+v (%v)", list, err)
	}
}

func TestOffers(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	shop, works := f.provider("Card Shop"), f.provider("Works Council")
	ikea, fnac := f.brand("Ikea"), f.brand("Fnac")
	in := OfferInput{
		ProviderID: shop, BrandID: ikea, Discount: 80, Fee: 50, MinAmount: 1000, MaxAmount: 15000,
		Notes: " E-cards at once ", CheckedOn: time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC),
	}
	id, err := f.store.CreateOffer(ctx, f.user, in)
	if err != nil {
		t.Fatal(err)
	}
	o, err := f.store.Offer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if o.ProviderName != "Card Shop" || o.Brand.Name != "Ikea" || o.Discount != 80 || o.Fee != 50 || o.MinAmount != 1000 ||
		o.MaxAmount != 15000 || o.Notes != "E-cards at once" || !o.CheckedOn.Equal(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("offer = %+v", o)
	}
	if got := o.Price(3000); got != 2810 {
		t.Errorf("price of 30 € = %d, want 2810", got)
	}

	// One offer per provider and brand.
	var inv Invalid
	if _, err := f.store.CreateOffer(ctx, f.user, in); !errors.As(err, &inv) || inv["provider"] != "provider.exists" {
		t.Errorf("second offer: %v", err)
	}
	f.offer(works, ikea, 50)
	f.offer(works, fnac, 60)
	in.ProviderID = works
	if _, err := f.store.UpdateOffer(ctx, f.user, id, 1, in); !errors.As(err, &inv) || inv["provider"] != "provider.exists" {
		t.Errorf("move onto another offer: %v", err)
	}
	for name, c := range map[string]struct {
		edit  func(*OfferInput)
		field string
	}{
		"brand":    {func(in *OfferInput) { in.BrandID = 999 }, "brand"},
		"provider": {func(in *OfferInput) { in.ProviderID = 999 }, "provider"},
		"discount": {func(in *OfferInput) { in.Discount = 1000 }, "discount"},
		"negative": {func(in *OfferInput) { in.Fee = -1 }, "fee"},
		"bounds":   {func(in *OfferInput) { in.MinAmount, in.MaxAmount = 2000, 1000 }, "max_amount"},
		"date":     {func(in *OfferInput) { in.CheckedOn = time.Time{} }, "checked_on"},
		"notes":    {func(in *OfferInput) { in.Notes = strings.Repeat("a", MaxNotes+1) }, "notes"},
	} {
		in := OfferInput{ProviderID: shop, BrandID: fnac, Discount: 50, CheckedOn: f.now}
		c.edit(&in)
		if _, err := f.store.CreateOffer(ctx, f.user, in); !errors.As(err, &inv) || inv[c.field] == "" {
			t.Errorf("%s: %v, want an invalid %s", name, err, c.field)
		}
	}

	in.ProviderID, in.Discount, in.MinAmount, in.MaxAmount = shop, 85, 0, 0
	if _, err := f.store.UpdateOffer(ctx, f.user, id, 1, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.UpdateOffer(ctx, f.user, id, 1, in); !errors.Is(err, ErrConflict) {
		t.Errorf("old version: %v, want ErrConflict", err)
	}
	if _, err := f.store.UpdateOffer(ctx, f.user, 999, 1, in); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing offer: %v, want ErrNotFound", err)
	}

	// Best discount first.
	list, err := f.store.Offers(ctx, OfferFilter{BrandID: ikea})
	if err != nil || len(list) != 2 || list[0].ProviderName != "Card Shop" || list[0].Discount != 85 || list[0].MaxAmount != 0 ||
		list[1].ProviderName != "Works Council" {
		t.Errorf("offers of the brand = %+v (%v)", list, err)
	}
	if list, err := f.store.Offers(ctx, OfferFilter{ProviderID: works}); err != nil || len(list) != 2 || list[0].Brand.Name != "Fnac" {
		t.Errorf("offers of the provider = %+v (%v)", list, err)
	}
	if list, err := f.store.Offers(ctx, OfferFilter{}); err != nil || len(list) != 3 {
		t.Errorf("every offer = %d (%v)", len(list), err)
	}
}

func TestOfferPrice(t *testing.T) {
	for _, c := range []struct {
		discount, fee, face, want int64
	}{
		{80, 0, 3000, 2760},
		{75, 0, 2999, 2774}, // 224.925 rounds to 225
		{0, 50, 1000, 1050},
		{55, 0, 10, 9}, // 0.55 rounds to 1
	} {
		if got := (Offer{Discount: c.discount, Fee: c.fee}).Price(c.face); got != c.want {
			t.Errorf("price of %d at %d‰ + %d = %d, want %d", c.face, c.discount, c.fee, got, c.want)
		}
	}
}

func TestProviderNamesShareTheirKey(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	f.provider("Comité d’Entreprise")
	shop := f.provider("Card Shop")
	var inv Invalid
	for _, name := range []string{"COMITÉ  d’entreprise", "Comite\u0301 d’Entreprise"} {
		if _, err := f.store.CreateProvider(ctx, f.user, ProviderInput{Name: name}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
			t.Errorf("create %q: %v, want name.taken", name, err)
		}
	}
	if _, err := f.store.UpdateProvider(ctx, f.user, shop, 1, ProviderInput{Name: "comité d’entreprise"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("rename to a taken name: %v, want name.taken", err)
	}
	old, err := f.store.UpdateProvider(ctx, f.user, shop, 1, ProviderInput{Name: "CARD SHOP"})
	if err != nil || old.Name != "Card Shop" {
		t.Errorf("change the case of its own name: %+v (%v)", old, err)
	}
}

func TestOfferCheckedOn(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	in := OfferInput{ProviderID: f.provider("Card Shop"), BrandID: f.brand("Ikea"), Discount: 50}
	var inv Invalid
	in.CheckedOn = f.now.AddDate(0, 0, 2)
	if _, err := f.store.CreateOffer(ctx, f.user, in); !errors.As(err, &inv) || inv["checked_on"] != "checked_on.future" {
		t.Errorf("checked in two days: %v, want checked_on.future", err)
	}
	// Tomorrow in UTC is today in the time zones ahead of it.
	in.CheckedOn = f.now.AddDate(0, 0, 1)
	if _, err := f.store.CreateOffer(ctx, f.user, in); err != nil {
		t.Errorf("checked tomorrow: %v", err)
	}
}

func TestCompareOffers(t *testing.T) {
	plain := Offer{Discount: 50}                  // −5 %
	fee := Offer{Discount: 80, Fee: 500}          // −8 %, 5 EUR a card
	big := Offer{Discount: 100, MinAmount: 10000} // −10 % from 100 EUR
	small := Offer{Discount: 60, MaxAmount: 2000} // −6 % up to 20 EUR
	for name, c := range map[string]struct {
		a, b Offer
		face int64
		want int
	}{
		"the fee outweighs the discount at 50 EUR": {plain, fee, 0, -1},
		"not at 500 EUR":           {plain, fee, 50000, 1},
		"compared at its minimum":  {big, plain, 0, -1},
		"compared at its maximum":  {small, plain, 0, -1},
		"out of bounds comes last": {big, plain, 5000, 1},
		"within bounds":            {big, plain, 20000, -1},
	} {
		if got := CompareOffers(c.a, c.b, c.face); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if big.Reference(0) != 10000 || small.Reference(0) != 2000 || plain.Reference(0) != ReferenceAmount || plain.Reference(3000) != 3000 {
		t.Error("references")
	}
}
