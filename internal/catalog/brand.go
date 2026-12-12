package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // decodes the JPEG logos
	_ "image/png"  // decodes the PNG logos
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/naming"
)

// Limits of the logos.
const (
	// MaxLogoSize is the size of a logo, in bytes.
	MaxLogoSize = 256 << 10
	// MaxLogoSide is the width and the height of a logo, in pixels.
	MaxLogoSide = 1024
)

// LogoTypes are the media types of the logos, sniffed from the content and
// decoded whole before they are stored. No SVG: it may hold scripts; no
// WebP: the standard library does not decode it.
var LogoTypes = []string{"image/png", "image/jpeg"}

// BrandProblems lists every problem an Invalid of a brand may hold, for
// the tests of the messages.
var BrandProblems = []string{"name", "name.taken", "color", "barcode_format", "logo.empty", "logo.size", "logo.type", "logo.dimensions", "logo.damaged"}

// Palette are the colors given to new brands, picked from their name: the
// colors of the cards before the brands had their own.
var Palette = naming.Palette

// Ink is the dark text color on light brand colors.
const Ink = "#151515"

// Brand is a brand of cards.
type Brand struct {
	ID   int64
	Name string
	// Color is the background of the brand's cards, "#rrggbb".
	Color string
	// BarcodeFormat is the format the card form proposes for the brand.
	BarcodeFormat barcode.Format
	// LogoType is the media type of the logo, empty without one; LogoHash
	// names its content in its URL (naming.LogoHash).
	LogoType  string
	LogoHash  string
	Version   int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// HasLogo tells whether the brand has a logo.
func (b Brand) HasLogo() bool { return b.LogoType != "" }

// OnColor is the color of a text on the brand's color.
func (b Brand) OnColor() string { return OnColor(b.Color) }

// BrandInput is a brand as the form gives it.
type BrandInput struct {
	Name string
	// Color is "#rrggbb", in any case.
	Color         string
	BarcodeFormat barcode.Format
}

func (in *BrandInput) clean() Invalid {
	inv := Invalid{}
	var ok bool
	if in.Name, ok = CleanName(in.Name); !ok {
		inv["name"] = "name"
	}
	in.Color = strings.ToLower(strings.TrimSpace(in.Color))
	if !ValidColor(in.Color) {
		inv["color"] = "color"
	}
	switch {
	case in.BarcodeFormat == "":
		in.BarcodeFormat = barcode.None
	case !in.BarcodeFormat.Valid():
		inv["barcode_format"] = "barcode_format"
	}
	return inv
}

// ValidColor tells whether s is a color "#rrggbb", in lower case.
func ValidColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// DefaultColor picks a color of the palette from a brand name.
func DefaultColor(name string) string { return naming.DefaultColor(name) }

// OnColor returns the text color of the higher contrast on a background
// "#rrggbb": white or ink.
func OnColor(color string) string {
	if !ValidColor(color) {
		return Ink
	}
	// Relative luminance and contrast ratios of WCAG 2.
	luminance := func(hex string) float64 {
		var l float64
		for i, weight := range []float64{0.2126, 0.7152, 0.0722} {
			v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
			c := float64(v) / 255
			if c <= 0.04045 {
				c /= 12.92
			} else {
				c = math.Pow((c+0.055)/1.055, 2.4)
			}
			l += weight * c
		}
		return l
	}
	l := luminance(color)
	if 1.05/(l+0.05) >= (l+0.05)/(luminance(Ink)+0.05) {
		return "#ffffff"
	}
	return Ink
}

const brandColumns = "id, name, color, barcode_format, logo_type, logo_hash, version, created_at, updated_at"

// scanBrand scans the brandColumns, then the extra columns into extra.
func scanBrand(row interface{ Scan(...any) error }, extra ...any) (Brand, error) {
	var (
		b      Brand
		format string
	)
	err := row.Scan(append([]any{&b.ID, &b.Name, &b.Color, &format, &b.LogoType, &b.LogoHash, &b.Version, &b.CreatedAt, &b.UpdatedAt}, extra...)...)
	b.BarcodeFormat = barcode.Format(format)
	return b, err
}

// Brands returns every brand, by name.
func (s *Store) Brands(ctx context.Context) ([]Brand, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+brandColumns+" FROM brands ORDER BY name_key, id")
	if err != nil {
		return nil, fmt.Errorf("list brands: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []Brand
	for rows.Next() {
		b, err := scanBrand(rows)
		if err != nil {
			return nil, fmt.Errorf("list brands: %w", err)
		}
		list = append(list, b)
	}
	return list, rows.Err()
}

// Brand returns a brand.
func (s *Store) Brand(ctx context.Context, id int64) (Brand, error) {
	b, err := scanBrand(s.db.QueryRowContext(ctx, "SELECT "+brandColumns+" FROM brands WHERE id = $1", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Brand{}, ErrNotFound
	}
	if err != nil {
		return Brand{}, fmt.Errorf("read brand: %w", err)
	}
	return b, nil
}

// CreateBrand creates a brand and returns its id.
func (s *Store) CreateBrand(ctx context.Context, userID int64, in BrandInput) (int64, error) {
	if err := in.clean().orNil(); err != nil {
		return 0, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now().UTC()
		err := tx.QueryRowContext(ctx, `INSERT INTO brands (name, name_key, color, barcode_format,
    created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $5, $6, $6) ON CONFLICT DO NOTHING RETURNING id`,
			in.Name, naming.Key(in.Name), in.Color, in.BarcodeFormat, userID, now).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return Invalid{"name": "name.taken"}
		}
		if err != nil {
			return fmt.Errorf("create brand: %w", err)
		}
		return nil
	})
	return id, err
}

// UpdateBrand changes a brand, unless it changed since version, and
// returns it as it was. An edited brand is no longer implicit.
func (s *Store) UpdateBrand(ctx context.Context, userID, id int64, version int, in BrandInput) (Brand, error) {
	if err := in.clean().orNil(); err != nil {
		return Brand{}, err
	}
	var old Brand
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockBrand(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE brands SET name = $1, name_key = $2, color = $3, barcode_format = $4,
    implicit = FALSE, version = version + 1, updated_by = $5, updated_at = $6
WHERE id = $7 AND version = $8`,
			in.Name, naming.Key(in.Name), in.Color, in.BarcodeFormat, userID, s.now().UTC(), id, version)
		if uniqueViolation(err) {
			return Invalid{"name": "name.taken"}
		}
		if err != nil {
			return fmt.Errorf("update brand: %w", err)
		}
		return updated(ctx, tx, res, "brands", id)
	})
	return old, err
}

// lockBrand locks a brand and returns it.
func lockBrand(ctx context.Context, tx *sql.Tx, id int64) (Brand, error) {
	if err := lock(ctx, tx, "brands", id); err != nil {
		return Brand{}, err
	}
	b, err := scanBrand(tx.QueryRowContext(ctx, "SELECT "+brandColumns+" FROM brands WHERE id = $1", id))
	if err != nil {
		return Brand{}, fmt.Errorf("read brand: %w", err)
	}
	return b, nil
}

// BrandUse is what refers to a brand.
type BrandUse struct {
	// Cards counts the cards of the brand, in every wallet of the instance.
	Cards int
	// Offers counts the offers on the brand.
	Offers int
}

// InUse tells whether the brand cannot be deleted.
func (u BrandUse) InUse() bool { return u.Cards > 0 || u.Offers > 0 }

// BrandUse counts what refers to a brand.
func (s *Store) BrandUse(ctx context.Context, id int64) (BrandUse, error) {
	var u BrandUse
	err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM cards WHERE brand_id = $1),
    (SELECT count(*) FROM offers WHERE brand_id = $1)`, id).Scan(&u.Cards, &u.Offers)
	if err != nil {
		return BrandUse{}, fmt.Errorf("count the use of brand: %w", err)
	}
	return u, nil
}

// DeleteBrand deletes a brand that no card refers to, and returns it.
func (s *Store) DeleteBrand(ctx context.Context, id int64) (Brand, error) {
	var old Brand
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockBrand(ctx, tx, id); err != nil {
			return err
		}
		if used, err := inUse(ctx, tx, id, "brand_id", "cards", "offers"); err != nil {
			return fmt.Errorf("delete brand: %w", err)
		} else if used {
			return ErrInUse
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM brands WHERE id = $1", id); err != nil {
			return fmt.Errorf("delete brand: %w", err)
		}
		return nil
	})
	return old, err
}

// DropImplicitBrand deletes a brand that a card created (EnsureBrand) and
// nobody edited, once nothing refers to it: a card that moves to another
// brand, or is deleted, does not leave its name published to the instance.
// Called by the transactions that unlink a card from its brand.
func DropImplicitBrand(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	if err := lock(ctx, tx, "brands", id); errors.Is(err, ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM brands WHERE id = $1 AND implicit AND logo IS NULL
    AND NOT EXISTS (SELECT 1 FROM cards WHERE brand_id = $1)
    AND NOT EXISTS (SELECT 1 FROM offers WHERE brand_id = $1)`, id)
	if err != nil {
		return false, fmt.Errorf("drop implicit brand: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetLogo sets the logo of a brand: a PNG or JPEG image of at most
// MaxLogoSize bytes and MaxLogoSide pixels per side, its type sniffed from
// the content, that decodes whole.
func (s *Store) SetLogo(ctx context.Context, userID, id int64, data []byte) error {
	if err := checkLogo(data); err != nil {
		return err
	}
	return s.setLogo(ctx, userID, id, 0, http.DetectContentType(data), data)
}

func checkLogo(data []byte) error {
	switch {
	case len(data) == 0:
		return Invalid{"logo": "logo.empty"}
	case len(data) > MaxLogoSize:
		return Invalid{"logo": "logo.size"}
	case !slices.Contains(LogoTypes, http.DetectContentType(data)):
		return Invalid{"logo": "logo.type"}
	}
	// The dimensions first: a small file may claim a huge image.
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Invalid{"logo": "logo.damaged"}
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxLogoSide || cfg.Height > MaxLogoSide {
		return Invalid{"logo": "logo.dimensions"}
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return Invalid{"logo": "logo.damaged"}
	}
	return nil
}

// DeleteLogo removes the logo of a brand, unless the brand changed since
// version (0 for any version).
func (s *Store) DeleteLogo(ctx context.Context, userID, id int64, version int) error {
	return s.setLogo(ctx, userID, id, version, "", nil)
}

// setLogo sets the logo of a brand at version, any when 0.
func (s *Store) setLogo(ctx context.Context, userID, id int64, version int, kind string, data []byte) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		hash := ""
		if data != nil {
			hash = naming.LogoHash(data)
		}
		res, err := tx.ExecContext(ctx, `UPDATE brands SET logo = $1, logo_type = $2, logo_hash = $3, implicit = FALSE,
    version = version + 1, updated_by = $4, updated_at = $5
WHERE id = $6 AND ($7 = 0 OR version = $7)`, data, kind, hash, userID, s.now().UTC(), id, version)
		if err != nil {
			return fmt.Errorf("set logo: %w", err)
		}
		return updated(ctx, tx, res, "brands", id)
	})
}

// Logo returns a brand and its logo; ErrNotFound when it has none.
func (s *Store) Logo(ctx context.Context, id int64) (Brand, []byte, error) {
	var data []byte
	b, err := scanBrand(s.db.QueryRowContext(ctx, "SELECT "+brandColumns+", logo FROM brands WHERE id = $1 AND logo IS NOT NULL", id), &data)
	if errors.Is(err, sql.ErrNoRows) {
		return Brand{}, nil, ErrNotFound
	}
	if err != nil {
		return Brand{}, nil, fmt.Errorf("read logo: %w", err)
	}
	return b, data, nil
}

// EnsureBrand returns the id of the brand of a name, cleaned by CleanName,
// creating it when there is none, implicit: in the color DefaultColor
// picks, with the barcode format. It locks the brand, which DeleteBrand then cannot
// delete before tx ends. Called by the transactions that link cards to
// their brand.
func EnsureBrand(ctx context.Context, tx *sql.Tx, userID int64, name string, format barcode.Format, now time.Time) (id int64, created bool, err error) {
	if !format.Valid() {
		format = barcode.None
	}
	// A brand deleted between the SELECT and its lock, or created between
	// the SELECT and the INSERT, by a concurrent transaction: try again.
	for range 3 {
		err := tx.QueryRowContext(ctx, "SELECT id FROM brands WHERE name_key = $1", naming.Key(name)).Scan(&id)
		switch {
		case err == nil:
			if err := lock(ctx, tx, "brands", id); !errors.Is(err, ErrNotFound) {
				return id, false, err
			}
		case errors.Is(err, sql.ErrNoRows):
			err := tx.QueryRowContext(ctx, `INSERT INTO brands (name, name_key, color, barcode_format, implicit,
    created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, TRUE, $5, $5, $6, $6) ON CONFLICT DO NOTHING RETURNING id`,
				name, naming.Key(name), DefaultColor(name), format, userID, now.UTC()).Scan(&id)
			if err == nil {
				return id, true, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return 0, false, fmt.Errorf("create brand: %w", err)
			}
		default:
			return 0, false, fmt.Errorf("find brand: %w", err)
		}
	}
	return 0, false, errors.New("find brand: changed concurrently")
}
