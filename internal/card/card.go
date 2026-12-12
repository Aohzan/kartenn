// Package card keeps the gift cards, vouchers and loyalty cards. A card
// belongs to exactly one wallet: every member of the wallet views, edits
// and archives it; its creator and the wallet's owners delete it.
//
// Every method takes the acting user and checks their membership in the
// card's wallet in the same transaction: a user who is not a member gets
// ErrNotFound, as for a card that does not exist.
//
// The number, PIN and barcode value are encrypted (internal/secret); the
// last 4 characters of the number stay readable, and an HMAC of the
// normalized number finds the duplicates.
package card

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// Kind is the kind of a card.
type Kind string

// Kinds of cards.
const (
	// Gift is a gift card: its balance is its face value minus what was
	// spent with it.
	Gift Kind = "gift"
	// Voucher is used once, and has no balance.
	Voucher Kind = "voucher"
	// Loyalty is a loyalty card: a number and a barcode, no value.
	Loyalty Kind = "loyalty"
)

// Kinds lists the kinds in the order of the card form.
var Kinds = []Kind{Gift, Voucher, Loyalty}

// Valid tells whether k is a known kind.
func (k Kind) Valid() bool { return k == Gift || k == Voucher || k == Loyalty }

// HasValue tells whether cards of the kind have a face value and a price.
func (k Kind) HasValue() bool { return k != Loyalty }

// Currency of the amounts: the only one until there is a need for others.
const Currency = "EUR"

// Limits of the fields, in characters, and of the amounts, in cents.
const (
	MaxLabel  = 80
	MaxNumber = 64
	MaxPIN    = 32
	MaxNotes  = 2000
	MaxAmount = 100_000_000
)

// DefaultBarcode is the barcode format the form proposes: the one of most
// gift cards.
const DefaultBarcode = barcode.Code128

// Purposes of the ciphertexts, which bind each to its column; codePurpose
// binds them to their card too.
const (
	purposeNumber  = "card.number"
	purposePIN     = "card.pin"
	purposeBarcode = "card.barcode"
)

// codePurpose binds a code to its column and its card: a ciphertext copied
// to another row does not open.
func codePurpose(purpose string, cardID int64) string {
	return purpose + ":" + strconv.FormatInt(cardID, 10)
}

// MinLast4 is the length of normalized number from which its last 4
// characters are kept in clear: a shorter code would be readable whole.
const MinLast4 = 8

var (
	// ErrNotFound means that the card does not exist, or that the user is
	// not a member of its wallet.
	ErrNotFound = errors.New("card not found")
	// ErrNotAllowed means that only the card's creator and the wallet's
	// owners may do this.
	ErrNotAllowed = errors.New("only the creator of the card and the owners of its wallet may do this")
	// ErrConflict means that the card changed since the form was opened.
	ErrConflict = errors.New("the card changed meanwhile")
	// ErrNoKey means that KARTENN_ENCRYPTION_KEY is not set: cards cannot
	// be created.
	ErrNoKey = errors.New("KARTENN_ENCRYPTION_KEY is not set")
)

// Invalid lists the invalid fields of an Input: field name to problem, the
// end of a message key, such as "brand" or "face_value.spent".
type Invalid map[string]string

func (inv Invalid) Error() string {
	fields := make([]string, 0, len(inv))
	for f := range inv {
		fields = append(fields, f)
	}
	return "invalid card: " + strings.Join(fields, ", ")
}

// Problems lists every problem an Invalid may hold, for the tests of the
// messages.
var Problems = []string{
	"wallet", "wallet.move", "expires_on", "kind", "brand", "label", "face_value", "price_paid",
	"number", "number.required", "pin", "barcode_format", "barcode_value", "barcode_value.required", "notes",
	"face_value.spent", "provider",
}

// Card is a card as a member of its wallet sees it, without its secrets.
type Card struct {
	ID         int64
	WalletID   int64
	WalletName string
	// WalletPersonal tells that the card is in the user's personal wallet.
	WalletPersonal bool
	Kind           Kind
	// BrandID is the card's brand, Brand its name.
	BrandID int64
	Brand   string
	// BrandLogo is the version of the brand when it has a logo, which the
	// URL of the logo carries; 0 without a logo.
	BrandLogo int
	// ProviderID is the provider the card was bought from, 0 when unknown;
	// ProviderName its name.
	ProviderID   int64
	ProviderName string
	Label        string
	// FaceValue is in cents, 0 for a loyalty card.
	FaceValue int64
	// PricePaid is in cents, nil when unknown.
	PricePaid *int64
	Currency  string
	// ExpiresOn is the last valid day, at 00:00 UTC; zero when none.
	ExpiresOn time.Time
	// Last4 are the last 4 characters of the number, empty without one.
	Last4         string
	HasNumber     bool
	HasPIN        bool
	BarcodeFormat barcode.Format
	Notes         string
	// ArchivedAt is when the card was archived, zero when it is not.
	ArchivedAt time.Time
	// Spent is the sum of the transactions of a gift card, in cents.
	Spent int64
	// UsedAt is when a voucher was used, zero while it is not.
	UsedAt  time.Time
	Version int
	// CreatedBy is the user who created the card, 0 once deleted.
	CreatedBy     int64
	CreatedByName string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// CanDelete tells whether the user may delete the card: its creator
	// and the owners of its wallet.
	CanDelete bool
}

// Archived tells whether the card is archived.
func (c Card) Archived() bool { return !c.ArchivedAt.IsZero() }

// HasExpiry tells whether the card has an expiry date.
func (c Card) HasExpiry() bool { return !c.ExpiresOn.IsZero() }

// HasPrice tells whether the price paid is known.
func (c Card) HasPrice() bool { return c.PricePaid != nil && c.FaceValue > 0 }

// Discount is 1 - price paid / face value, in thousandths: 50 for 5 %.
// It is negative when fees made the card cost more than its value.
func (c Card) Discount() int64 {
	if !c.HasPrice() {
		return 0
	}
	// Rounded half away from zero.
	n := (c.FaceValue - *c.PricePaid) * 1000
	if n >= 0 {
		return (n + c.FaceValue/2) / c.FaceValue
	}
	return (n - c.FaceValue/2) / c.FaceValue
}

// Paid is the price paid in cents, 0 when unknown.
func (c Card) Paid() int64 {
	if c.PricePaid == nil {
		return 0
	}
	return *c.PricePaid
}

// Balance is what is left on a gift card, in cents: its face value minus
// its transactions. 0 for the other kinds.
func (c Card) Balance() int64 {
	if c.Kind != Gift {
		return 0
	}
	return max(0, c.FaceValue-c.Spent)
}

// HasBarcode tells whether the card has a barcode to draw.
func (c Card) HasBarcode() bool {
	return c.BarcodeFormat != barcode.None
}

// HasCodes tells whether the card has something to show at the checkout:
// a number, a PIN or a barcode.
func (c Card) HasCodes() bool {
	return c.HasNumber || c.HasPIN || c.HasBarcode()
}

// Used tells whether a voucher was used, or a gift card spent entirely.
func (c Card) Used() bool {
	switch c.Kind {
	case Gift:
		return c.Balance() == 0
	case Voucher:
		return !c.UsedAt.IsZero()
	}
	return false
}

// Value is what the card is still worth at the checkout, in cents: the
// balance of a gift card, the face value of a voucher not used yet.
func (c Card) Value() int64 {
	switch {
	case c.Kind == Gift:
		return c.Balance()
	case c.Kind == Voucher && !c.Used():
		return c.FaceValue
	}
	return 0
}

// Secrets are the decrypted codes of a card.
type Secrets struct {
	Number string
	PIN    string
	// BarcodeValue is empty when the barcode encodes the number.
	BarcodeValue string
}

// Barcode is the value the barcode encodes: its own, or the number.
func (s Secrets) Barcode() string {
	if s.BarcodeValue != "" {
		return s.BarcodeValue
	}
	return s.Number
}

// Input is a card as the form or an API gives it. Kind is ignored by
// Update: a card keeps its kind.
type Input struct {
	WalletID int64
	Kind     Kind
	// Brand is the name of the card's brand, created when there is none.
	Brand string
	// ProviderID is the provider the card was bought from, 0 when unknown.
	ProviderID    int64
	Label         string
	FaceValue     int64
	PricePaid     *int64
	ExpiresOn     time.Time
	Number        string
	PIN           string
	BarcodeFormat barcode.Format
	BarcodeValue  string
	Notes         string
}

// clean normalizes the input and checks it.
func (in *Input) clean() Invalid {
	inv := Invalid{}
	if !in.Kind.Valid() {
		inv["kind"] = "kind"
	}
	var ok bool
	if in.Brand, ok = catalog.CleanName(in.Brand); !ok {
		inv["brand"] = "brand"
	}
	if in.Label, ok = cleanText(in.Label, MaxLabel); !ok {
		inv["label"] = "label"
	}
	if in.Notes, ok = cleanNotes(in.Notes); !ok {
		inv["notes"] = "notes"
	}
	if in.Kind.HasValue() {
		if in.FaceValue <= 0 && in.Kind == Gift || in.FaceValue < 0 || in.FaceValue > MaxAmount {
			inv["face_value"] = "face_value"
		}
		if in.PricePaid != nil && (*in.PricePaid < 0 || *in.PricePaid > MaxAmount) {
			inv["price_paid"] = "price_paid"
		}
		if in.ProviderID < 0 {
			inv["provider"] = "provider"
		}
	} else {
		// A loyalty card is a number and a barcode.
		in.FaceValue, in.PricePaid, in.ExpiresOn, in.PIN, in.ProviderID = 0, nil, time.Time{}, "", 0
	}
	if !in.ExpiresOn.IsZero() {
		y, m, d := in.ExpiresOn.Date()
		in.ExpiresOn = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		if y < 2000 || y > 9999 {
			inv["expires_on"] = "expires_on"
		}
	}

	in.Number = strings.Join(strings.Fields(in.Number), "")
	switch {
	case !printable(in.Number) || utf8.RuneCountInString(in.Number) > MaxNumber:
		inv["number"] = "number"
	case in.Number == "" && in.Kind == Loyalty:
		inv["number"] = "number.required"
	}
	in.PIN = strings.Join(strings.Fields(in.PIN), "")
	if !printable(in.PIN) || utf8.RuneCountInString(in.PIN) > MaxPIN {
		inv["pin"] = "pin"
	}
	in.BarcodeValue = strings.TrimSpace(in.BarcodeValue)
	if in.BarcodeValue == in.Number {
		in.BarcodeValue = ""
	}
	switch {
	case in.BarcodeFormat == "":
		in.BarcodeFormat = barcode.None
	case !in.BarcodeFormat.Valid():
		inv["barcode_format"] = "barcode_format"
	}
	if !printable(strings.ReplaceAll(in.BarcodeValue, " ", "")) || len(in.BarcodeValue) > barcode.MaxValueLength {
		inv["barcode_value"] = "barcode_value"
	} else if in.BarcodeFormat != barcode.None && inv["number"] == "" && inv["barcode_format"] == "" {
		value := in.BarcodeValue
		if value == "" {
			value = in.Number
		}
		switch {
		case value == "":
			inv["barcode_value"] = "barcode_value.required"
		case barcode.Check(in.BarcodeFormat, value) != nil:
			inv["barcode_value"] = "barcode_value"
		}
	}
	if len(inv) == 0 {
		return nil
	}
	return inv
}

// cleanText trims a one-line text and checks it: at most max characters,
// without control nor format characters.
func cleanText(s string, maxLen int) (string, bool) {
	s = strings.TrimSpace(s)
	return s, utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxLen &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// cleanNotes trims notes, which may hold line breaks.
func cleanNotes(s string) (string, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	return s, utf8.ValidString(s) && utf8.RuneCountInString(s) <= MaxNotes &&
		!strings.ContainsFunc(s, func(r rune) bool {
			return r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r))
		})
}

// printable tells whether s has only printable characters, and no spaces.
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsPrint(r) || unicode.IsSpace(r)
	})
}

// Normalize returns the form of a number that its HMAC is computed on:
// its letters and digits, in upper case. "6000-1234 abc" is "60001234ABC".
func Normalize(number string) string {
	var b strings.Builder
	for _, r := range number {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToUpper(r))
		}
	}
	return b.String()
}

// last4 returns the last 4 characters of the normalized number, "" when
// it has fewer than MinLast4.
func last4(number string) string {
	n := []rune(Normalize(number))
	if len(n) < MinLast4 {
		return ""
	}
	return string(n[len(n)-4:])
}

// Store keeps the cards in the database.
type Store struct {
	db   *sql.DB
	keys *secret.Keyring
	now  func() time.Time
	// files is the directory of the attachments, "" without them.
	files string
}

// NewStore returns a store on db. keys encrypts the codes: nil when
// KARTENN_ENCRYPTION_KEY is not set, and no card can then be created nor
// read. now is the clock, nil for time.Now.
func NewStore(db *sql.DB, keys *secret.Keyring, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, keys: keys, now: now}
}

// Enabled tells whether the store has an encryption key.
func (s *Store) Enabled() bool { return s.keys != nil }

// Create creates a card in a wallet of which the user is a member, and
// returns its id.
func (s *Store) Create(ctx context.Context, userID int64, in Input) (int64, error) {
	if s.keys == nil {
		return 0, ErrNoKey
	}
	if inv := in.clean(); inv != nil {
		return 0, inv
	}
	var (
		id    int64
		brand newBrand
	)
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := s.joinable(ctx, tx, in.WalletID, userID); err != nil {
			return err
		}
		now := s.now().UTC()
		var err error
		if brand, err = s.linkCatalog(ctx, tx, userID, in); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO cards (wallet_id, kind, brand_id, provider_id, label, face_value, price_paid,
    currency, expires_on, barcode_format, notes, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13)
RETURNING id`,
			in.WalletID, in.Kind, brand.id, nullID(in.ProviderID), in.Label, nullAmount(in.FaceValue), in.PricePaid, Currency,
			nullDate(in.ExpiresOn), in.BarcodeFormat, in.Notes, userID, now).Scan(&id)
		if err != nil {
			return fmt.Errorf("create card: %w", err)
		}
		// Sealed once the id is known, which their purpose binds them to.
		enc := s.seal(id, in)
		if _, err := tx.ExecContext(ctx, `UPDATE cards SET number_enc = $1, number_last4 = $2, number_hmac = $3,
    pin_enc = $4, barcode_value_enc = $5 WHERE id = $6`,
			enc.number, enc.last4, enc.hmac, enc.pin, enc.barcode, id); err != nil {
			return fmt.Errorf("create card: %w", err)
		}
		return nil
	})
	if err == nil {
		brand.log(ctx, userID, id)
	}
	return id, err
}

// newBrand is the brand of a card, which the card's transaction may have
// created.
type newBrand struct {
	id      int64
	created bool
	// dropped is the implicit brand the card left and that was deleted, 0
	// for none.
	dropped int64
}

// linkCatalog finds or creates the brand of the input, and locks it, then
// its provider: neither is deleted before tx ends.
func (s *Store) linkCatalog(ctx context.Context, tx *sql.Tx, userID int64, in Input) (newBrand, error) {
	id, created, err := catalog.EnsureBrand(ctx, tx, userID, in.Brand, in.BarcodeFormat, s.now())
	if err != nil {
		return newBrand{}, err
	}
	if in.ProviderID != 0 {
		if err := catalog.LockProvider(ctx, tx, in.ProviderID); errors.Is(err, catalog.ErrNotFound) {
			return newBrand{}, Invalid{"provider": "provider"}
		} else if err != nil {
			return newBrand{}, err
		}
	}
	return newBrand{id: id, created: created}, nil
}

// log logs the creation of the brand, and the deletion of the brand the
// card left, once the card is committed.
func (b newBrand) log(ctx context.Context, userID, cardID int64) {
	if b.created {
		slog.InfoContext(ctx, "brand created", "brand", b.id, "card", cardID, "user", userID)
	}
	if b.dropped != 0 {
		slog.InfoContext(ctx, "brand deleted", "brand", b.dropped, "reason", "implicit brand without cards",
			"card", cardID, "user", userID)
	}
}

// dropBrand deletes the implicit brand a card left, when nothing else
// refers to it.
func (b *newBrand) dropBrand(ctx context.Context, tx *sql.Tx, left int64) error {
	if left == b.id {
		return nil
	}
	dropped, err := catalog.DropImplicitBrand(ctx, tx, left)
	if dropped {
		b.dropped = left
	}
	return err
}

// Update changes a card of a wallet of which the user is a member, unless
// it changed since version. Moving it to another wallet takes it away from
// the members of its wallet, as deleting it would: it is for its creator
// and the owners, who must be members of the other wallet too. The card
// keeps its kind.
func (s *Store) Update(ctx context.Context, userID, cardID int64, version int, in Input) error {
	if s.keys == nil {
		return ErrNoKey
	}
	var brand newBrand
	err := s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.get(ctx, tx, userID, cardID)
		if err != nil {
			return err
		}
		in.Kind = c.Kind
		if inv := in.clean(); inv != nil {
			return inv
		}
		if in.WalletID != c.WalletID {
			if !c.CanDelete {
				return Invalid{"wallet": "wallet.move"}
			}
			// Both wallets, in the order of their ids so that two moves
			// between them lock them in the same order.
			for _, id := range []int64{min(c.WalletID, in.WalletID), max(c.WalletID, in.WalletID)} {
				if err := wallet.Lock(ctx, tx, id); err != nil {
					return notFound(err)
				}
			}
			if _, err := wallet.RoleIn(ctx, tx, in.WalletID, userID); err != nil {
				return notFound(err)
			}
		}
		if brand, err = s.linkCatalog(ctx, tx, userID, in); err != nil {
			return err
		}
		enc := s.seal(cardID, in)
		res, err := tx.ExecContext(ctx, `UPDATE cards SET wallet_id = $1, brand_id = $2, label = $3, face_value = $4,
    price_paid = $5, expires_on = $6, number_enc = $7, number_last4 = $8, number_hmac = $9, pin_enc = $10,
    barcode_format = $11, barcode_value_enc = $12, notes = $13, provider_id = $14, version = version + 1, updated_at = $15
WHERE id = $16 AND version = $17`,
			in.WalletID, brand.id, in.Label, nullAmount(in.FaceValue), in.PricePaid, nullDate(in.ExpiresOn),
			enc.number, enc.last4, enc.hmac, enc.pin, in.BarcodeFormat, enc.barcode, in.Notes, nullID(in.ProviderID),
			s.now().UTC(), cardID, version)
		if err != nil {
			return fmt.Errorf("update card: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrConflict
		}
		if err := brand.dropBrand(ctx, tx, c.BrandID); err != nil {
			return err
		}
		// After the UPDATE, which locks the card against a concurrent
		// spending.
		if c.Kind == Gift {
			spent, err := spentOn(ctx, tx, cardID)
			if err != nil {
				return err
			}
			if in.FaceValue < spent {
				return Invalid{"face_value": "face_value.spent"}
			}
		}
		return nil
	})
	if err == nil {
		brand.log(ctx, userID, cardID)
	}
	return err
}

// joinable locks a wallet and checks that the user may put cards in it:
// any member may.
func (s *Store) joinable(ctx context.Context, tx *sql.Tx, walletID, userID int64) error {
	err := wallet.Lock(ctx, tx, walletID)
	if err == nil {
		_, err = wallet.RoleIn(ctx, tx, walletID, userID)
	}
	return notFound(err)
}

// notFound turns the wallet's ErrNotFound into the card's.
func notFound(err error) error {
	if errors.Is(err, wallet.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// sealed are the encrypted codes of an input.
type sealed struct {
	number, pin, barcode, hmac []byte
	last4                      string
}

func (s *Store) seal(cardID int64, in Input) sealed {
	var out sealed
	if in.Number != "" {
		out.number = s.keys.Seal(codePurpose(purposeNumber, cardID), []byte(in.Number))
		out.last4 = last4(in.Number)
		out.hmac = s.keys.MAC([]byte(Normalize(in.Number)))
	}
	if in.PIN != "" {
		out.pin = s.keys.Seal(codePurpose(purposePIN, cardID), []byte(in.PIN))
	}
	if in.BarcodeValue != "" {
		out.barcode = s.keys.Seal(codePurpose(purposeBarcode, cardID), []byte(in.BarcodeValue))
	}
	return out
}

// Filter selects the cards of List.
type Filter struct {
	// WalletID is the wallet of the cards, 0 for every wallet of the user.
	WalletID int64
	// Archived selects the archived cards instead of the others.
	Archived bool
}

// cardColumns are the columns of a Card, for a query on cards c joined with
// the membership m of the user in the card's wallet w, its brand b and its
// provider pr.
const cardColumns = `c.id, c.wallet_id, w.name, w.personal, c.kind, c.brand_id, b.name,
    CASE WHEN b.logo_type <> '' THEN b.version ELSE 0 END,
    coalesce(c.provider_id, 0), coalesce(pr.name, ''), c.label,
    coalesce(c.face_value, 0), c.price_paid, c.currency, c.expires_on, c.number_last4,
    c.number_enc IS NOT NULL, c.pin_enc IS NOT NULL, c.barcode_format, c.notes, c.archived_at,
    (SELECT coalesce(sum(t.amount), 0) FROM transactions t WHERE t.card_id = c.id), c.used_at, c.version,
    coalesce(c.created_by, 0), coalesce(u.name, ''), c.created_at, c.updated_at,
    m.role = 'owner' OR coalesce(c.created_by = m.user_id, false)`

const cardFrom = `
FROM cards c
JOIN wallets w ON w.id = c.wallet_id
JOIN brands b ON b.id = c.brand_id
LEFT JOIN providers pr ON pr.id = c.provider_id
JOIN wallet_members m ON m.wallet_id = c.wallet_id AND m.user_id = $1
LEFT JOIN users u ON u.id = c.created_by`

type scanner interface{ Scan(dest ...any) error }

func scanCard(row scanner) (Card, error) {
	var (
		c         Card
		price     sql.NullInt64
		expires   sql.NullTime
		archived  sql.NullTime
		used      sql.NullTime
		barcodeFm string
	)
	err := row.Scan(&c.ID, &c.WalletID, &c.WalletName, &c.WalletPersonal, &c.Kind, &c.BrandID, &c.Brand,
		&c.BrandLogo, &c.ProviderID, &c.ProviderName, &c.Label,
		&c.FaceValue, &price, &c.Currency, &expires, &c.Last4,
		&c.HasNumber, &c.HasPIN, &barcodeFm, &c.Notes, &archived, &c.Spent, &used, &c.Version,
		&c.CreatedBy, &c.CreatedByName, &c.CreatedAt, &c.UpdatedAt, &c.CanDelete)
	if err != nil {
		return Card{}, err
	}
	if price.Valid {
		c.PricePaid = &price.Int64
	}
	if expires.Valid {
		c.ExpiresOn = expires.Time.UTC()
	}
	if archived.Valid {
		c.ArchivedAt = archived.Time
	}
	if used.Valid {
		c.UsedAt = used.Time
	}
	c.BarcodeFormat = barcode.Format(barcodeFm)
	return c, nil
}

// List returns the cards of the user's wallets that the filter selects:
// soonest expiry first, then by brand.
func (s *Store) List(ctx context.Context, userID int64, f Filter) ([]Card, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cardColumns+cardFrom+`
WHERE ($2 = 0 OR c.wallet_id = $2) AND (c.archived_at IS NOT NULL) = $3
ORDER BY c.expires_on IS NULL, c.expires_on, lower(b.name), c.id`, userID, f.WalletID, f.Archived)
	if err != nil {
		return nil, fmt.Errorf("list cards: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var cards []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, fmt.Errorf("list cards: %w", err)
		}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// Saved is what buying the cards of the user's wallets at a discount
// saved, in cents: the face value minus the price paid, summed over every
// card with both, archived ones included; over the cards of one wallet
// when walletID is not 0. Computed, never stored.
func (s *Store) Saved(ctx context.Context, userID, walletID int64) (int64, error) {
	var saved int64
	// The CAST keeps a bigint on PostgreSQL, whose sum of bigints is a
	// numeric.
	err := s.db.QueryRowContext(ctx, `SELECT CAST(coalesce(sum(c.face_value - c.price_paid), 0) AS BIGINT)
FROM cards c
JOIN wallet_members m ON m.wallet_id = c.wallet_id AND m.user_id = $1
WHERE ($2 = 0 OR c.wallet_id = $2) AND c.face_value > 0 AND c.price_paid IS NOT NULL`,
		userID, walletID).Scan(&saved)
	if err != nil {
		return 0, fmt.Errorf("sum the savings: %w", err)
	}
	return saved, nil
}

// Get returns a card of a wallet of which the user is a member.
func (s *Store) Get(ctx context.Context, userID, cardID int64) (Card, error) {
	var c Card
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		c, err = s.get(ctx, tx, userID, cardID)
		return err
	})
	return c, err
}

func (s *Store) get(ctx context.Context, tx *sql.Tx, userID, cardID int64) (Card, error) {
	c, err := scanCard(tx.QueryRowContext(ctx, `SELECT `+cardColumns+cardFrom+` WHERE c.id = $2`, userID, cardID))
	if errors.Is(err, sql.ErrNoRows) {
		return Card{}, ErrNotFound
	}
	if err != nil {
		return Card{}, fmt.Errorf("read card: %w", err)
	}
	return c, nil
}

// Secrets returns the decrypted codes of a card of a wallet of which the
// user is a member.
func (s *Store) Secrets(ctx context.Context, userID, cardID int64) (Secrets, error) {
	if s.keys == nil {
		return Secrets{}, ErrNoKey
	}
	var number, pin, value []byte
	err := s.db.QueryRowContext(ctx, `SELECT c.number_enc, c.pin_enc, c.barcode_value_enc`+cardFrom+` WHERE c.id = $2`,
		userID, cardID).Scan(&number, &pin, &value)
	if errors.Is(err, sql.ErrNoRows) {
		return Secrets{}, ErrNotFound
	}
	if err != nil {
		return Secrets{}, fmt.Errorf("read card: %w", err)
	}
	var out Secrets
	for _, f := range []struct {
		dst     *string
		purpose string
		enc     []byte
	}{{&out.Number, purposeNumber, number}, {&out.PIN, purposePIN, pin}, {&out.BarcodeValue, purposeBarcode, value}} {
		if f.enc == nil {
			continue
		}
		plain, err := s.keys.Open(codePurpose(f.purpose, cardID), f.enc)
		if err != nil {
			return Secrets{}, fmt.Errorf("card %d, %s: %w", cardID, f.purpose, err)
		}
		*f.dst = string(plain)
	}
	return out, nil
}

// Duplicates returns the other cards of the user's wallets with the same
// number as a card of theirs, archived ones included.
func (s *Store) Duplicates(ctx context.Context, userID, cardID int64) ([]Card, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cardColumns+cardFrom+`
JOIN cards o ON o.number_hmac = c.number_hmac AND o.id <> c.id
JOIN wallet_members om ON om.wallet_id = o.wallet_id AND om.user_id = $1
WHERE o.id = $2
ORDER BY c.id`, userID, cardID)
	if err != nil {
		return nil, fmt.Errorf("find duplicates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var cards []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, fmt.Errorf("find duplicates: %w", err)
		}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// FindByNumber returns the cards of the user's wallets whose number is
// number once normalized, archived ones included: the duplicates of a card
// to create.
func (s *Store) FindByNumber(ctx context.Context, userID int64, number string) ([]Card, error) {
	if s.keys == nil {
		return nil, ErrNoKey
	}
	normalized := Normalize(number)
	if normalized == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+cardColumns+cardFrom+`
WHERE c.number_hmac = $2
ORDER BY c.id`, userID, s.keys.MAC([]byte(normalized)))
	if err != nil {
		return nil, fmt.Errorf("find cards by number: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var cards []Card
	for rows.Next() {
		c, err := scanCard(rows)
		if err != nil {
			return nil, fmt.Errorf("find cards by number: %w", err)
		}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// SetArchived archives or unarchives a card of a wallet of which the user
// is a member.
func (s *Store) SetArchived(ctx context.Context, userID, cardID int64, archived bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.get(ctx, tx, userID, cardID)
		if err != nil || c.Archived() == archived {
			return err
		}
		now := s.now().UTC()
		var at any
		if archived {
			at = now
		}
		_, err = tx.ExecContext(ctx,
			"UPDATE cards SET archived_at = $1, version = version + 1, updated_at = $2 WHERE id = $3", at, now, cardID)
		if err != nil {
			return fmt.Errorf("archive card: %w", err)
		}
		return nil
	})
}

// Delete deletes a card, for its creator or an owner of its wallet.
func (s *Store) Delete(ctx context.Context, userID, cardID int64) error {
	var (
		files []int64
		brand newBrand
	)
	err := s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.lockCard(ctx, tx, userID, cardID)
		if err != nil {
			return err
		}
		if !c.CanDelete {
			return ErrNotAllowed
		}
		// The rows of the attachments go with the card; their files after
		// the commit.
		if files, err = attachmentIDs(ctx, tx, "SELECT id FROM attachments WHERE card_id = $1", cardID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM cards WHERE id = $1", cardID); err != nil {
			return fmt.Errorf("delete card: %w", err)
		}
		return brand.dropBrand(ctx, tx, c.BrandID)
	})
	if err == nil {
		s.removeFiles(ctx, files...)
		brand.log(ctx, userID, cardID)
	}
	return err
}

// CheckKeys checks at startup that the keyring opens every card: without a
// key, that there are no cards; with one, that no code nor attachment was
// sealed by a key it does not hold. It returns how many codes and files
// an older key sealed, which rotate-key seals again.
func (s *Store) CheckKeys(ctx context.Context) (stale int, err error) {
	if s.keys == nil {
		var cards bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM cards)").Scan(&cards); err != nil {
			return 0, fmt.Errorf("count cards: %w", err)
		}
		if cards {
			return 0, errors.New("KARTENN_ENCRYPTION_KEY is required: the database holds cards")
		}
		return 0, nil
	}
	unknown := map[secret.ID]bool{}
	check := func(enc []byte) {
		id, _ := secret.KeyOf(enc)
		switch {
		case !s.keys.Knows(id):
			unknown[id] = true
		case id != s.keys.Current():
			stale++
		}
	}
	err = s.eachCode(ctx, s.db, func(_ int64, _ string, enc []byte) error {
		check(enc)
		return nil
	})
	if err != nil {
		return 0, err
	}
	// The attachments are read whole: a few files of at most MaxFileSize.
	if err := s.eachFile(ctx, func(_ int64, sealed []byte) error {
		check(sealed)
		return nil
	}); err != nil {
		return 0, err
	}
	if len(unknown) > 0 {
		ids := make([]string, 0, len(unknown))
		for id := range unknown {
			ids = append(ids, id.String())
		}
		return 0, fmt.Errorf("card codes were sealed by keys %s, neither KARTENN_ENCRYPTION_KEY nor one of KARTENN_ENCRYPTION_OLD_KEYS", strings.Join(ids, ", "))
	}
	return stale, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// eachCode calls fn with every encrypted code of the cards: the card id,
// the column, the ciphertext.
func (s *Store) eachCode(ctx context.Context, q querier, fn func(id int64, column string, enc []byte) error) error {
	rows, err := q.QueryContext(ctx, "SELECT id, number_enc, pin_enc, barcode_value_enc FROM cards ORDER BY id")
	if err != nil {
		return fmt.Errorf("read codes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			id                   int64
			number, pin, barcode []byte
		)
		if err := rows.Scan(&id, &number, &pin, &barcode); err != nil {
			return fmt.Errorf("read codes: %w", err)
		}
		for column, enc := range map[string][]byte{"number_enc": number, "pin_enc": pin, "barcode_value_enc": barcode} {
			if enc == nil {
				continue
			}
			if err := fn(id, column, enc); err != nil {
				return err
			}
		}
	}
	return rows.Err()
}

func nullAmount(cents int64) any {
	if cents == 0 {
		return nil
	}
	return cents
}

func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func nullDate(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// tx runs fn in a transaction, committed when fn returns no error.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
