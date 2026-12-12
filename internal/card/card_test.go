package card

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/db"
	"github.com/Aohzan/kartenn/internal/secret"
	"github.com/Aohzan/kartenn/internal/wallet"
)

// fixture is a card store with users, wallets and a settable clock. The
// card codes are made up.
type fixture struct {
	t    *testing.T
	db   *sql.DB
	keys *secret.Keyring
	// keyBytes is the master key of keys.
	keyBytes []byte
	// files is the directory of the attachments.
	files   string
	store   *Store
	wallets *wallet.Store
	now     time.Time
}

func newKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, secret.KeySize)
	_, _ = rand.Read(k)
	return k
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: database, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	f.keyBytes = newKey(t)
	if f.keys, err = secret.NewKeyring(f.keyBytes); err != nil {
		t.Fatal(err)
	}
	f.files = filepath.Join(t.TempDir(), "attachments")
	f.store = NewStore(database, f.keys, clock).WithFiles(f.files)
	f.wallets = wallet.NewStore(database, clock)
	return f
}

// user creates a user and returns their id and personal wallet.
func (f *fixture) user(name string) (id, personal int64) {
	f.t.Helper()
	ctx := f.t.Context()
	if err := f.db.QueryRowContext(ctx,
		"INSERT INTO users (name, email, oidc_issuer, oidc_sub) VALUES ($1, $2, $3, $4) RETURNING id",
		name, strings.ToLower(name)+"@example.org", "https://auth.example.org", name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	if err := f.wallets.EnsurePersonal(ctx, id); err != nil {
		f.t.Fatal(err)
	}
	ws, err := f.wallets.List(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return id, ws[0].ID
}

// shared creates a shared wallet of owner with the members.
func (f *fixture) shared(owner int64, members ...int64) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	id, err := f.wallets.Create(ctx, owner, "Foyer")
	if err != nil {
		f.t.Fatal(err)
	}
	for _, m := range members {
		token, err := f.wallets.CreateInvite(ctx, owner, id)
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := f.wallets.Join(ctx, m, token); err != nil {
			f.t.Fatal(err)
		}
	}
	return id
}

func price(cents int64) *int64 { return &cents }

func giftInput(walletID int64) Input {
	return Input{
		WalletID: walletID, Kind: Gift, Brand: " Ikea ", FaceValue: 3000, PricePaid: price(2760),
		ExpiresOn: time.Date(2027, 11, 4, 15, 0, 0, 0, time.UTC),
		Number:    "1234 5678 9012 3456 789", PIN: "0042", BarcodeFormat: barcode.Code128,
	}
}

func (f *fixture) create(userID int64, in Input) int64 {
	f.t.Helper()
	id, err := f.store.Create(f.t.Context(), userID, in)
	if err != nil {
		f.t.Fatalf("create: %v", err)
	}
	return id
}

func TestCreateAndRead(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	id := f.create(alice, giftInput(personal))

	c, err := f.store.Get(ctx, alice, id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Brand != "Ikea" || c.Kind != Gift || c.FaceValue != 3000 || *c.PricePaid != 2760 || c.Currency != "EUR" ||
		c.Last4 != "6789" || !c.HasNumber || !c.HasPIN || c.BarcodeFormat != barcode.Code128 ||
		!c.WalletPersonal || c.CreatedBy != alice || c.CreatedByName != "Alice" || !c.CanDelete || c.Version != 1 {
		t.Errorf("card = %+v", c)
	}
	if want := time.Date(2027, 11, 4, 0, 0, 0, 0, time.UTC); !c.ExpiresOn.Equal(want) || !c.CreatedAt.Equal(f.now) {
		t.Errorf("expires %v, created %v", c.ExpiresOn, c.CreatedAt)
	}
	if c.Discount() != 80 {
		t.Errorf("discount %d‰", c.Discount())
	}

	s, err := f.store.Secrets(ctx, alice, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Number != "1234567890123456789" || s.PIN != "0042" || s.BarcodeValue != "" || s.Barcode() != s.Number {
		t.Errorf("secrets = %+v", s)
	}

	// The codes are encrypted at rest; the number's HMAC is that of its
	// normalized form.
	var number, pin, mac []byte
	if err := f.db.QueryRowContext(ctx, "SELECT number_enc, pin_enc, number_hmac FROM cards WHERE id = $1", id).
		Scan(&number, &pin, &mac); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(number, []byte("123456")) || bytes.Contains(pin, []byte("0042")) {
		t.Error("codes stored in clear")
	}
	if !bytes.Equal(mac, f.keys.MAC([]byte("1234567890123456789"))) {
		t.Error("number_hmac is not the HMAC of the normalized number")
	}
}

func TestValidation(t *testing.T) {
	f := newFixture(t)
	alice, personal := f.user("Alice")
	for name, c := range map[string]struct {
		edit  func(*Input)
		field string
		want  string
	}{
		"no brand":          {func(in *Input) { in.Brand = "  " }, "brand", "brand"},
		"long brand":        {func(in *Input) { in.Brand = strings.Repeat("é", catalog.MaxName+1) }, "brand", "brand"},
		"control in brand":  {func(in *Input) { in.Brand = "Ik\u202eea" }, "brand", "brand"},
		"bad kind":          {func(in *Input) { in.Kind = "coupon" }, "kind", "kind"},
		"no face value":     {func(in *Input) { in.FaceValue = 0 }, "face_value", "face_value"},
		"huge face value":   {func(in *Input) { in.FaceValue = MaxAmount + 1 }, "face_value", "face_value"},
		"negative price":    {func(in *Input) { in.PricePaid = price(-1) }, "price_paid", "price_paid"},
		"long number":       {func(in *Input) { in.Number = strings.Repeat("1", MaxNumber+1) }, "number", "number"},
		"long PIN":          {func(in *Input) { in.PIN = strings.Repeat("1", MaxPIN+1) }, "pin", "pin"},
		"unknown format":    {func(in *Input) { in.BarcodeFormat = "code11" }, "barcode_format", "barcode_format"},
		"no barcode value":  {func(in *Input) { in.Number = "" }, "barcode_value", "barcode_value.required"},
		"not an EAN-13":     {func(in *Input) { in.BarcodeFormat = barcode.EAN13 }, "barcode_value", "barcode_value"},
		"long notes":        {func(in *Input) { in.Notes = strings.Repeat("x", MaxNotes+1) }, "notes", "notes"},
		"loyalty no number": {func(in *Input) { in.Kind, in.Number = Loyalty, "" }, "number", "number.required"},
	} {
		in := giftInput(personal)
		c.edit(&in)
		_, err := f.store.Create(t.Context(), alice, in)
		var inv Invalid
		if !errors.As(err, &inv) || inv[c.field] != c.want {
			t.Errorf("%s: err = %v, want %s: %s", name, err, c.field, c.want)
		}
		for _, problem := range inv {
			if !contains(Problems, problem) {
				t.Errorf("%s: problem %q is not in Problems", name, problem)
			}
		}
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM cards").Scan(&n); err != nil || n != 0 {
		t.Errorf("cards = %d (%v), want none", n, err)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestKinds(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")

	// A loyalty card has no value, price nor expiry.
	in := giftInput(personal)
	in.Kind, in.BarcodeFormat = Loyalty, barcode.EAN13
	in.Number = "4006381333931"
	c, err := f.store.Get(ctx, alice, f.create(alice, in))
	if err != nil {
		t.Fatal(err)
	}
	if c.FaceValue != 0 || c.PricePaid != nil || c.HasExpiry() || c.HasPrice() || c.Discount() != 0 {
		t.Errorf("loyalty card = %+v", c)
	}

	// A voucher may have no value; its barcode may differ from its number.
	in = giftInput(personal)
	in.Kind, in.FaceValue, in.PricePaid = Voucher, 0, nil
	in.BarcodeFormat, in.BarcodeValue = barcode.QR, "https://example.org/v/KARTENN-1"
	id := f.create(alice, in)
	if s, err := f.store.Secrets(ctx, alice, id); err != nil || s.Barcode() != "https://example.org/v/KARTENN-1" {
		t.Errorf("voucher secrets = %+v, %v", s, err)
	}

	// A card without number nor barcode.
	in = giftInput(personal)
	in.Number, in.PIN, in.BarcodeFormat = "", "", barcode.None
	c, err = f.store.Get(ctx, alice, f.create(alice, in))
	if err != nil || c.HasNumber || c.HasPIN || c.Last4 != "" {
		t.Errorf("card without codes = %+v, %v", c, err)
	}
}

func TestOnlyMembersSeeCards(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	eve, evePersonal := f.user("Eve")
	foyer := f.shared(alice, bob)
	id := f.create(alice, giftInput(foyer))

	if _, err := f.store.Get(ctx, bob, id); err != nil {
		t.Errorf("member Get: %v", err)
	}
	notFound := map[string]error{}
	_, notFound["Get"] = f.store.Get(ctx, eve, id)
	_, notFound["Secrets"] = f.store.Secrets(ctx, eve, id)
	notFound["Update"] = f.store.Update(ctx, eve, id, 1, giftInput(foyer))
	notFound["SetArchived"] = f.store.SetArchived(ctx, eve, id, true)
	notFound["Delete"] = f.store.Delete(ctx, eve, id)
	_, notFound["Create in another's wallet"] = f.store.Create(ctx, eve, giftInput(foyer))
	notFound["Move to another's wallet"] = f.store.Update(ctx, alice, id, 1, giftInput(evePersonal))
	for name, err := range notFound {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s by a non-member: %v, want ErrNotFound", name, err)
		}
	}
	if cards, err := f.store.List(ctx, eve, Filter{}); err != nil || len(cards) != 0 {
		t.Errorf("Eve lists %d cards (%v)", len(cards), err)
	}
	if cards, err := f.store.List(ctx, eve, Filter{WalletID: foyer}); err != nil || len(cards) != 0 {
		t.Errorf("Eve lists %d cards of the wallet (%v)", len(cards), err)
	}
	if c, err := f.store.Get(ctx, alice, id); err != nil || c.WalletID != foyer || c.Version != 1 {
		t.Errorf("the card changed: %+v, %v", c, err)
	}
}

func TestDeleteIsForTheCreatorAndOwners(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	carol, _ := f.user("Carol")
	foyer := f.shared(alice, bob, carol)
	byBob := f.create(bob, giftInput(foyer))
	byCarol := f.create(carol, giftInput(foyer))

	if c, _ := f.store.Get(ctx, bob, byCarol); c.CanDelete {
		t.Error("Bob may delete Carol's card")
	}
	if err := f.store.Delete(ctx, bob, byCarol); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a member deletes another's card: %v, want ErrNotAllowed", err)
	}
	if err := f.store.Delete(ctx, bob, byBob); err != nil {
		t.Errorf("the creator deletes their card: %v", err)
	}
	if err := f.store.Delete(ctx, alice, byCarol); err != nil {
		t.Errorf("an owner deletes a member's card: %v", err)
	}
	if err := f.store.Delete(ctx, alice, byCarol); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted twice: %v, want ErrNotFound", err)
	}
}

func TestUpdate(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	bob, _ := f.user("Bob")
	foyer := f.shared(alice, bob)
	id := f.create(alice, giftInput(personal))

	in := giftInput(foyer)
	in.Kind = Loyalty // ignored: a card keeps its kind
	in.Brand, in.PIN, in.Number, in.ExpiresOn = "IKEA Rennes", "", "9999 0000 1111", time.Time{}
	f.now = f.now.Add(time.Hour)
	if err := f.store.Update(ctx, alice, id, 1, in); err != nil {
		t.Fatal(err)
	}
	c, err := f.store.Get(ctx, bob, id)
	if err != nil {
		t.Fatalf("Bob reads the moved card: %v", err)
	}
	if c.Kind != Gift || c.Brand != "IKEA Rennes" || c.HasPIN || c.Last4 != "1111" || c.HasExpiry() ||
		c.WalletID != foyer || c.Version != 2 || !c.UpdatedAt.Equal(f.now) || c.CanDelete {
		t.Errorf("updated card = %+v", c)
	}
	if err := f.store.Update(ctx, bob, id, 1, in); !errors.Is(err, ErrConflict) {
		t.Errorf("update of an old version: %v, want ErrConflict", err)
	}
	in.Brand = ""
	var inv Invalid
	if err := f.store.Update(ctx, bob, id, 2, in); !errors.As(err, &inv) {
		t.Errorf("invalid update: %v", err)
	}
}

func TestArchive(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	id := f.create(alice, giftInput(personal))
	other := f.create(alice, giftInput(personal))

	if err := f.store.SetArchived(ctx, alice, id, true); err != nil {
		t.Fatal(err)
	}
	active, _ := f.store.List(ctx, alice, Filter{})
	archived, _ := f.store.List(ctx, alice, Filter{Archived: true})
	if len(active) != 1 || active[0].ID != other || len(archived) != 1 || archived[0].ID != id || !archived[0].Archived() {
		t.Errorf("active %v, archived %v", active, archived)
	}
	// The wallet holds an archived card: it stays.
	if err := f.store.SetArchived(ctx, alice, id, false); err != nil {
		t.Fatal(err)
	}
	if c, _ := f.store.Get(ctx, alice, id); c.Archived() || c.Version != 3 {
		t.Errorf("unarchived card = %+v", c)
	}
}

func TestDuplicates(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	bob, bobPersonal := f.user("Bob")
	first := f.create(alice, giftInput(personal))
	in := giftInput(personal)
	in.Number = "1234-5678-9012-3456-789" // the same, written otherwise
	second := f.create(alice, in)
	// Bob's card with the same number stays out of Alice's view.
	f.create(bob, giftInput(bobPersonal))

	dups, err := f.store.Duplicates(ctx, alice, first)
	if err != nil || len(dups) != 1 || dups[0].ID != second {
		t.Errorf("duplicates of the first card = %v, %v", dups, err)
	}
	if dups, err := f.store.Duplicates(ctx, bob, first); err != nil || len(dups) != 0 {
		t.Errorf("duplicates of another's card = %v, %v", dups, err)
	}
	// Before a card is created: the cards of the user's wallets only.
	found, err := f.store.FindByNumber(ctx, alice, "12345678 90123456789")
	if err != nil || len(found) != 2 || found[0].ID != first || found[1].ID != second {
		t.Errorf("FindByNumber = %v, %v", found, err)
	}
	if found, err := f.store.FindByNumber(ctx, alice, "--"); err != nil || len(found) != 0 {
		t.Errorf("FindByNumber of no number = %v, %v", found, err)
	}
	if Normalize("ab-12 3") != "AB123" || last4("12-34 567-8") != "5678" || last4("1234-567") != "" || last4("1") != "" {
		t.Error("Normalize or last4")
	}
}

func TestListOrder(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	foyer := f.shared(alice)
	in := giftInput(personal)
	in.Brand, in.ExpiresOn = "Later", time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	later := f.create(alice, in)
	in.Brand, in.ExpiresOn = "Never", time.Time{}
	never := f.create(alice, in)
	in.WalletID, in.Brand, in.ExpiresOn = foyer, "Soon", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	soon := f.create(alice, in)

	cards, err := f.store.List(ctx, alice, Filter{})
	if err != nil || len(cards) != 3 || cards[0].ID != soon || cards[1].ID != later || cards[2].ID != never {
		t.Errorf("List = %v, %v", cards, err)
	}
	if cards, _ := f.store.List(ctx, alice, Filter{WalletID: foyer}); len(cards) != 1 || cards[0].ID != soon {
		t.Errorf("List of the wallet = %v", cards)
	}
}

func TestCheckKeys(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	noKey := NewStore(f.db, nil, nil)
	if _, err := noKey.CheckKeys(ctx); err != nil {
		t.Errorf("no key and no cards: %v", err)
	}
	alice, personal := f.user("Alice")
	if _, err := noKey.Create(ctx, alice, giftInput(personal)); !errors.Is(err, ErrNoKey) {
		t.Errorf("Create without key: %v, want ErrNoKey", err)
	}
	f.create(alice, giftInput(personal))
	if _, err := noKey.CheckKeys(ctx); err == nil || !strings.Contains(err.Error(), "KARTENN_ENCRYPTION_KEY is required") {
		t.Errorf("no key with cards: %v", err)
	}
	if stale, err := f.store.CheckKeys(ctx); err != nil || stale != 0 {
		t.Errorf("the right key: %d stale, %v", stale, err)
	}
	other, _ := secret.NewKeyring(newKey(t))
	if _, err := NewStore(f.db, other, nil).CheckKeys(ctx); err == nil || !strings.Contains(err.Error(), f.keys.Current().String()) {
		t.Errorf("another key: %v, want the unknown key id", err)
	}
	rotated, err := secret.NewKeyring(newKey(t), f.keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	// Number and PIN of the card, sealed by the old key.
	if stale, err := NewStore(f.db, rotated, nil).CheckKeys(ctx); err != nil || stale != 2 {
		t.Errorf("during a rotation: %d stale, %v; want 2", stale, err)
	}
}

func TestDiscount(t *testing.T) {
	for _, tc := range []struct {
		face, paid int64
		want       int64
	}{
		{3000, 2760, 80},
		{2000, 1999, 1},   // 0.5 ‰ rounds away from zero
		{2000, 2001, -1},  // so does -0.5 ‰
		{3000, 3150, -50}, // fees: the card cost more than its value
		{3000, 3000, 0},
		{3000, 0, 1000},
	} {
		c := Card{Kind: Gift, FaceValue: tc.face, PricePaid: price(tc.paid)}
		if got := c.Discount(); got != tc.want {
			t.Errorf("Discount of %d paid %d = %d, want %d", tc.face, tc.paid, got, tc.want)
		}
	}
	if (Card{Kind: Gift, FaceValue: 3000}).Discount() != 0 {
		t.Error("discount without a price")
	}
}

func TestMovingACardIsForTheCreatorAndOwners(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	bob, bobPersonal := f.user("Bob")
	foyer := f.shared(alice, bob)
	id := f.create(alice, giftInput(foyer))

	// Bob may edit the card, not take it to his own wallet.
	var inv Invalid
	if err := f.store.Update(ctx, bob, id, 1, giftInput(bobPersonal)); !errors.As(err, &inv) || inv["wallet"] != "wallet.move" {
		t.Errorf("member moves the card: %v, want wallet.move", err)
	}
	if err := f.store.Update(ctx, bob, id, 1, giftInput(foyer)); err != nil {
		t.Errorf("member edits the card: %v", err)
	}
	// Its creator may.
	if err := f.store.Update(ctx, alice, id, 2, giftInput(personal)); err != nil {
		t.Errorf("creator moves the card: %v", err)
	}
	// So may an owner of a card created by someone else.
	bobs := f.create(bob, giftInput(foyer))
	if err := f.store.Update(ctx, alice, bobs, 1, giftInput(personal)); err != nil {
		t.Errorf("owner moves a member's card: %v", err)
	}
}

func TestShortNumbersStayHidden(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	in := giftInput(personal)
	in.Number = "4821-937"
	id := f.create(alice, in)
	var stored string
	if err := f.db.QueryRowContext(ctx, "SELECT number_last4 FROM cards WHERE id = $1", id).Scan(&stored); err != nil || stored != "" {
		t.Errorf("number_last4 of a 7-character number = %q, %v", stored, err)
	}
	if c, _ := f.store.Get(ctx, alice, id); c.Last4 != "" || !c.HasNumber {
		t.Errorf("card = %+v", c)
	}
}

func TestCodesAreBoundToTheirCard(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	first := f.create(alice, giftInput(personal))
	second := f.create(alice, giftInput(personal))
	// The ciphertexts of the first card, copied to the second, do not open.
	if _, err := f.db.ExecContext(ctx, `UPDATE cards SET number_enc = (SELECT number_enc FROM cards WHERE id = $1),
    pin_enc = (SELECT pin_enc FROM cards WHERE id = $1) WHERE id = $2`, first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Secrets(ctx, alice, second); !errors.Is(err, secret.ErrCorrupt) {
		t.Errorf("codes of another card: %v, want ErrCorrupt", err)
	}
	if s, err := f.store.Secrets(ctx, alice, first); err != nil || s.PIN != "0042" {
		t.Errorf("codes of the first card: %+v, %v", s, err)
	}
}

func TestADeletedCreatorLeavesTheCardsReadable(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	foyer := f.shared(alice, bob)
	id := f.create(bob, giftInput(foyer))
	if _, err := f.db.ExecContext(ctx, "UPDATE cards SET created_by = NULL WHERE id = $1", id); err != nil {
		t.Fatal(err)
	}
	// Bob is now a plain member who did not create the card.
	if _, err := f.db.ExecContext(ctx, "UPDATE cards SET created_by = $1 WHERE id = $2", alice, f.create(alice, giftInput(foyer))); err != nil {
		t.Fatal(err)
	}
	c, err := f.store.Get(ctx, bob, id)
	if err != nil || c.CanDelete || c.CreatedBy != 0 {
		t.Fatalf("member reads a card of a deleted user: %+v, %v", c, err)
	}
	if list, err := f.store.List(ctx, bob, Filter{}); err != nil || len(list) != 2 {
		t.Errorf("List = %d cards, %v", len(list), err)
	}
	if c, err := f.store.Get(ctx, alice, id); err != nil || !c.CanDelete {
		t.Errorf("owner: %+v, %v", c, err)
	}
}

func TestExpiryYears(t *testing.T) {
	f := newFixture(t)
	alice, personal := f.user("Alice")
	in := giftInput(personal)
	var inv Invalid
	for _, year := range []int{1999, 10000} {
		in.ExpiresOn = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		if _, err := f.store.Create(f.t.Context(), alice, in); !errors.As(err, &inv) || inv["expires_on"] != "expires_on" {
			t.Errorf("expiry in %d: %v", year, err)
		}
	}
}

func TestCardsShareTheirBrand(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	bob, bobPersonal := f.user("Bob")
	first := f.create(alice, giftInput(personal))
	in := giftInput(bobPersonal)
	in.Brand, in.BarcodeFormat = "IKEA", barcode.QR
	second := f.create(bob, in)

	a, err := f.store.Get(ctx, alice, first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.store.Get(ctx, bob, second)
	if err != nil {
		t.Fatal(err)
	}
	if a.BrandID == 0 || a.BrandID != b.BrandID || b.Brand != "Ikea" {
		t.Errorf("brands %d %q and %d %q, want the first card's", a.BrandID, a.Brand, b.BrandID, b.Brand)
	}
	// The brand was created by the first card, in its barcode format.
	brands := catalog.NewStore(f.db, nil)
	brand, err := brands.Brand(ctx, a.BrandID)
	if err != nil {
		t.Fatal(err)
	}
	if brand.BarcodeFormat != barcode.Code128 || brand.Color != catalog.DefaultColor("Ikea") {
		t.Errorf("brand = %+v", brand)
	}
	if _, err := brands.DeleteBrand(ctx, a.BrandID); !errors.Is(err, catalog.ErrInUse) {
		t.Errorf("delete a brand with cards: %v, want ErrInUse", err)
	}

	// Renaming the card's brand links it to another brand; the first one
	// keeps the other card.
	in.Brand = "Fnac"
	if err := f.store.Update(ctx, bob, second, 1, in); err != nil {
		t.Fatal(err)
	}
	if b, err = f.store.Get(ctx, bob, second); err != nil || b.BrandID == a.BrandID || b.Brand != "Fnac" {
		t.Errorf("renamed: %d %q (%v)", b.BrandID, b.Brand, err)
	}
	if err := f.store.Delete(ctx, alice, first); err != nil {
		t.Fatal(err)
	}
	// Created by a card and never edited, the brand goes with its last
	// card.
	if _, err := brands.Brand(ctx, a.BrandID); !errors.Is(err, catalog.ErrNotFound) {
		t.Errorf("implicit brand without cards: %v, want ErrNotFound", err)
	}
}

func TestCardProvider(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	providers := catalog.NewStore(f.db, nil)
	shop, err := providers.CreateProvider(ctx, alice, catalog.ProviderInput{Name: "Card Shop"})
	if err != nil {
		t.Fatal(err)
	}
	in := giftInput(personal)
	in.ProviderID = shop
	id := f.create(alice, in)
	if c, err := f.store.Get(ctx, alice, id); err != nil || c.ProviderID != shop || c.ProviderName != "Card Shop" {
		t.Errorf("provider of the card: %d %q (%v)", c.ProviderID, c.ProviderName, err)
	}
	if _, err := providers.DeleteProvider(ctx, shop); !errors.Is(err, catalog.ErrInUse) {
		t.Errorf("delete a provider with cards: %v, want ErrInUse", err)
	}
	var inv Invalid
	in.ProviderID = 999
	if _, err := f.store.Create(ctx, alice, in); !errors.As(err, &inv) || inv["provider"] != "provider" {
		t.Errorf("missing provider: %v", err)
	}
	// Unknown, then dropped from a loyalty card.
	in.ProviderID = 0
	if err := f.store.Update(ctx, alice, id, 1, in); err != nil {
		t.Fatal(err)
	}
	if c, err := f.store.Get(ctx, alice, id); err != nil || c.ProviderID != 0 || c.ProviderName != "" {
		t.Errorf("card without a provider: %d %q (%v)", c.ProviderID, c.ProviderName, err)
	}
	loyalty := Input{WalletID: personal, Kind: Loyalty, Brand: "Shop", Number: "12345678", ProviderID: shop}
	if c, err := f.store.Get(ctx, alice, f.create(alice, loyalty)); err != nil || c.ProviderID != 0 {
		t.Errorf("loyalty card with a provider: %d (%v)", c.ProviderID, err)
	}
	if _, err := providers.DeleteProvider(ctx, shop); err != nil {
		t.Errorf("delete a provider without cards: %v", err)
	}
}

func TestSaved(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	bob, bobs := f.user("Bob")
	home := f.shared(alice, bob)
	saved := func(user, wallet, want int64) {
		t.Helper()
		if got, err := f.store.Saved(ctx, user, wallet); err != nil || got != want {
			t.Errorf("saved of user %d in wallet %d: %d (%v), want %d", user, wallet, got, err, want)
		}
	}
	saved(alice, 0, 0)

	f.create(alice, giftInput(personal)) // 30.00 for 27.60
	archived := f.create(alice, giftInput(personal))
	if err := f.store.SetArchived(ctx, alice, archived, true); err != nil {
		t.Fatal(err)
	}
	shared := giftInput(home)
	shared.FaceValue, shared.PricePaid = 5000, price(4600)
	f.create(bob, shared)
	noPrice := giftInput(personal)
	noPrice.PricePaid = nil
	f.create(alice, noPrice)
	fees := giftInput(bobs)
	fees.PricePaid = price(3050)
	f.create(bob, fees)

	saved(alice, 0, 240+240+400) // archived cards keep what they saved
	saved(alice, personal, 480)
	saved(alice, home, 400)
	saved(alice, bobs, 0) // not a member
	saved(bob, 0, 400-50)
}
