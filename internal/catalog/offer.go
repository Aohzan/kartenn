package catalog

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
)

// Limits of the offers.
const (
	// MaxDiscount is the highest discount, in thousandths: 99.9 %.
	MaxDiscount = 999
	// MaxAmount bounds the fees and amounts, in cents, as the cards'.
	MaxAmount = 100_000_000
	// MaxNotes is the length of the notes of an offer, in characters.
	MaxNotes = 200
)

// OfferProblems lists every problem an Invalid of an offer may hold, for
// the tests of the messages.
var OfferProblems = []string{
	"provider", "provider.exists", "brand", "discount", "fee", "min_amount", "max_amount", "max_amount.min",
	"notes", "checked_on", "checked_on.future",
}

// Offer is the discount of a provider on the cards of a brand.
type Offer struct {
	ID           int64
	ProviderID   int64
	ProviderName string
	Brand        Brand
	// Discount is in thousandths of the face value: 75 for 7.5 %.
	Discount int64
	// Fee is added to the price of each card, in cents.
	Fee int64
	// MinAmount and MaxAmount bound the face values sold, in cents; 0
	// without a bound.
	MinAmount, MaxAmount int64
	Notes                string
	// CheckedOn is the day the offer was last checked, at 00:00 UTC.
	CheckedOn time.Time
	Version   int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Price is what a card of the face value costs with the offer, in cents:
// the face value minus the discount, rounded to the cent, plus the fee.
func (o Offer) Price(face int64) int64 {
	return face - (face*o.Discount+500)/1000 + o.Fee
}

// ReferenceAmount is the face value at which offers are compared when
// none is given: 50 EUR, in cents.
const ReferenceAmount = 5000

// Sells tells whether the offer sells cards of the face value.
func (o Offer) Sells(face int64) bool {
	return (o.MinAmount == 0 || face >= o.MinAmount) && (o.MaxAmount == 0 || face <= o.MaxAmount)
}

// Reference is the face value at which the offer is compared: face when
// given, else ReferenceAmount brought within the offer's bounds.
func (o Offer) Reference(face int64) int64 {
	if face > 0 {
		return face
	}
	face = ReferenceAmount
	if o.MinAmount > 0 {
		face = max(face, o.MinAmount)
	}
	if o.MaxAmount > 0 {
		face = min(face, o.MaxAmount)
	}
	return face
}

// CompareOffers orders offers by what a card costs with them relative to
// its value, fee included, at the face value (0 for the reference of
// each): the cheaper first. An offer that does not sell the face value
// comes after those that do.
func CompareOffers(a, b Offer, face int64) int {
	if face > 0 && a.Sells(face) != b.Sells(face) {
		if a.Sells(face) {
			return -1
		}
		return 1
	}
	ra, rb := a.Reference(face), b.Reference(face)
	// a.Price(ra) / ra against b.Price(rb) / rb, in integers: at most
	// MaxAmount², far below the int64 limit.
	return cmp.Compare(a.Price(ra)*rb, b.Price(rb)*ra)
}

// OfferInput is an offer as the form gives it.
type OfferInput struct {
	ProviderID, BrandID  int64
	Discount, Fee        int64
	MinAmount, MaxAmount int64
	Notes                string
	CheckedOn            time.Time
}

// clean checks the input; now bounds the day it was checked, which may be
// tomorrow in UTC in the time zones ahead of it.
func (in *OfferInput) clean(now time.Time) Invalid {
	inv := Invalid{}
	if in.ProviderID <= 0 {
		inv["provider"] = "provider"
	}
	if in.BrandID <= 0 {
		inv["brand"] = "brand"
	}
	if in.Discount < 0 || in.Discount > MaxDiscount {
		inv["discount"] = "discount"
	}
	for field, v := range map[string]int64{"fee": in.Fee, "min_amount": in.MinAmount, "max_amount": in.MaxAmount} {
		if v < 0 || v > MaxAmount {
			inv[field] = field
		}
	}
	if in.MinAmount > 0 && in.MaxAmount > 0 && in.MinAmount > in.MaxAmount && inv["max_amount"] == "" {
		inv["max_amount"] = "max_amount.min"
	}
	var ok bool
	if in.Notes, ok = cleanText(in.Notes, MaxNotes); !ok {
		inv["notes"] = "notes"
	}
	y, m, d := in.CheckedOn.Date()
	in.CheckedOn = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	switch {
	case y < 2000 || y > 9999:
		inv["checked_on"] = "checked_on"
	case in.CheckedOn.After(now.UTC().AddDate(0, 0, 1)):
		inv["checked_on"] = "checked_on.future"
	}
	return inv
}

// OfferFilter selects the offers of Offers.
type OfferFilter struct {
	// BrandID and ProviderID select the offers of a brand or of a
	// provider; 0 for all.
	BrandID, ProviderID int64
}

const offerSelect = `SELECT o.id, o.provider_id, p.name, b.id, b.name, b.color, b.barcode_format, b.logo_type, b.logo_hash, b.version,
    b.created_at, b.updated_at, o.discount, o.fee,
    coalesce(o.min_amount, 0), coalesce(o.max_amount, 0), o.notes, o.checked_on, o.version, o.created_at, o.updated_at
FROM offers o
JOIN providers p ON p.id = o.provider_id
JOIN brands b ON b.id = o.brand_id`

func scanOffer(row interface{ Scan(...any) error }) (Offer, error) {
	var (
		o      Offer
		format string
	)
	b := &o.Brand
	err := row.Scan(&o.ID, &o.ProviderID, &o.ProviderName, &b.ID, &b.Name, &b.Color, &format, &b.LogoType, &b.LogoHash, &b.Version,
		&b.CreatedAt, &b.UpdatedAt, &o.Discount, &o.Fee,
		&o.MinAmount, &o.MaxAmount, &o.Notes, &o.CheckedOn, &o.Version, &o.CreatedAt, &o.UpdatedAt)
	b.BarcodeFormat = barcode.Format(format)
	o.CheckedOn = o.CheckedOn.UTC()
	return o, err
}

// Offers returns the offers the filter selects: the cheapest at the
// reference amount first (CompareOffers), then the best discount, then the
// most recently checked.
func (s *Store) Offers(ctx context.Context, f OfferFilter) ([]Offer, error) {
	rows, err := s.db.QueryContext(ctx, offerSelect+`
WHERE ($1 = 0 OR o.brand_id = $1) AND ($2 = 0 OR o.provider_id = $2)
ORDER BY o.discount DESC, o.checked_on DESC, p.name_key, o.id`, f.BrandID, f.ProviderID)
	if err != nil {
		return nil, fmt.Errorf("list offers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []Offer
	for rows.Next() {
		o, err := scanOffer(rows)
		if err != nil {
			return nil, fmt.Errorf("list offers: %w", err)
		}
		list = append(list, o)
	}
	// The cheapest at the reference amount first; the SQL order breaks
	// ties.
	slices.SortStableFunc(list, func(a, b Offer) int { return CompareOffers(a, b, 0) })
	return list, rows.Err()
}

// Offer returns an offer.
func (s *Store) Offer(ctx context.Context, id int64) (Offer, error) {
	o, err := scanOffer(s.db.QueryRowContext(ctx, offerSelect+" WHERE o.id = $1", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Offer{}, ErrNotFound
	}
	if err != nil {
		return Offer{}, fmt.Errorf("read offer: %w", err)
	}
	return o, nil
}

// lockPair locks the brand and the provider of an offer, which then cannot
// be deleted before tx ends: always the brand first.
func lockPair(ctx context.Context, tx *sql.Tx, in OfferInput) error {
	for _, l := range []struct {
		table, field string
		id           int64
	}{{"brands", "brand", in.BrandID}, {"providers", "provider", in.ProviderID}} {
		if err := lock(ctx, tx, l.table, l.id); errors.Is(err, ErrNotFound) {
			return Invalid{l.field: l.field}
		} else if err != nil {
			return err
		}
	}
	return nil
}

// CreateOffer creates the offer of a provider on a brand, which has none
// yet, and returns its id.
func (s *Store) CreateOffer(ctx context.Context, userID int64, in OfferInput) (int64, error) {
	if err := in.clean(s.now()).orNil(); err != nil {
		return 0, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockPair(ctx, tx, in); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `INSERT INTO offers (provider_id, brand_id, discount, fee, min_amount, max_amount,
    notes, checked_on, created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9, $10, $10) ON CONFLICT DO NOTHING RETURNING id`,
			in.ProviderID, in.BrandID, in.Discount, in.Fee, nullAmount(in.MinAmount), nullAmount(in.MaxAmount),
			in.Notes, in.CheckedOn, userID, s.now().UTC()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return Invalid{"provider": "provider.exists"}
		}
		if err != nil {
			return fmt.Errorf("create offer: %w", err)
		}
		return nil
	})
	return id, err
}

// UpdateOffer changes an offer, unless it changed since version, and
// returns it as it was.
func (s *Store) UpdateOffer(ctx context.Context, userID, id int64, version int, in OfferInput) (Offer, error) {
	if err := in.clean(s.now()).orNil(); err != nil {
		return Offer{}, err
	}
	var old Offer
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockOffer(ctx, tx, id); err != nil {
			return err
		}
		if err := lockPair(ctx, tx, in); err != nil {
			return err
		}
		var taken bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM offers WHERE provider_id = $1 AND brand_id = $2 AND id <> $3)",
			in.ProviderID, in.BrandID, id).Scan(&taken); err != nil {
			return fmt.Errorf("update offer: %w", err)
		}
		if taken {
			return Invalid{"provider": "provider.exists"}
		}
		res, err := tx.ExecContext(ctx, `UPDATE offers SET provider_id = $1, brand_id = $2, discount = $3, fee = $4,
    min_amount = $5, max_amount = $6, notes = $7, checked_on = $8, version = version + 1,
    updated_by = $9, updated_at = $10
WHERE id = $11 AND version = $12`,
			in.ProviderID, in.BrandID, in.Discount, in.Fee, nullAmount(in.MinAmount), nullAmount(in.MaxAmount),
			in.Notes, in.CheckedOn, userID, s.now().UTC(), id, version)
		if uniqueViolation(err) {
			return Invalid{"provider": "provider.exists"}
		}
		if err != nil {
			return fmt.Errorf("update offer: %w", err)
		}
		return updated(ctx, tx, res, "offers", id)
	})
	return old, err
}

// lockOffer locks an offer and returns it.
func lockOffer(ctx context.Context, tx *sql.Tx, id int64) (Offer, error) {
	if err := lock(ctx, tx, "offers", id); err != nil {
		return Offer{}, err
	}
	o, err := scanOffer(tx.QueryRowContext(ctx, offerSelect+" WHERE o.id = $1", id))
	if err != nil {
		return Offer{}, fmt.Errorf("read offer: %w", err)
	}
	return o, nil
}

// DeleteOffer deletes an offer, unless it changed since version (0 for
// any version), and returns it.
func (s *Store) DeleteOffer(ctx context.Context, id int64, version int) (Offer, error) {
	var old Offer
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockOffer(ctx, tx, id); err != nil {
			return err
		}
		if version != 0 && old.Version != version {
			return ErrConflict
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM offers WHERE id = $1", id); err != nil {
			return fmt.Errorf("delete offer: %w", err)
		}
		return nil
	})
	return old, err
}

func nullAmount(cents int64) any {
	if cents == 0 {
		return nil
	}
	return cents
}
