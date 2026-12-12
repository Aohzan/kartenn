package card

import (
	"bytes"
	"errors"
	"testing"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/secret"
)

func TestRotateKey(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	in := giftInput(personal)
	in.BarcodeFormat, in.BarcodeValue = barcode.QR, "KARTENN-QR-1"
	first := f.create(alice, in)
	second := f.create(alice, giftInput(personal))

	newKey := newKey(t)
	both, err := secret.NewKeyring(newKey, f.keyBytes)
	if err != nil {
		t.Fatal(err)
	}
	during := NewStore(f.db, both, nil)
	f.create(alice, giftInput(personal)) // a third card of the old key
	// A card created during the rotation is sealed by the new key.
	if _, err := during.Create(ctx, alice, giftInput(personal)); err != nil {
		t.Fatal(err)
	}

	r, err := during.RotateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Three cards of the old key: number and PIN each, a barcode value.
	if r.Codes != 7 || r.Numbers != 4 {
		t.Errorf("rotation = %+v, want 7 codes and 4 numbers", r)
	}
	if again, err := during.RotateKey(ctx); err != nil || again.Codes != 0 {
		t.Errorf("second rotation = %+v, %v; want nothing to do", again, err)
	}

	after, err := secret.NewKeyring(newKey)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(f.db, after, nil)
	if stale, err := store.CheckKeys(ctx); err != nil || stale != 0 {
		t.Errorf("CheckKeys with the new key only: %d stale, %v", stale, err)
	}
	s, err := store.Secrets(ctx, alice, first)
	if err != nil || s.Number != "1234567890123456789" || s.PIN != "0042" || s.BarcodeValue != "KARTENN-QR-1" {
		t.Errorf("secrets after rotation = %+v, %v", s, err)
	}
	// The duplicates are found with the new key's HMAC.
	if dups, err := store.Duplicates(ctx, alice, second); err != nil || len(dups) != 3 {
		t.Errorf("duplicates after rotation = %d, %v", len(dups), err)
	}
	var mac []byte
	if err := f.db.QueryRowContext(ctx, "SELECT number_hmac FROM cards WHERE id = $1", first).Scan(&mac); err != nil ||
		!bytes.Equal(mac, after.MAC([]byte("1234567890123456789"))) {
		t.Errorf("number_hmac is not under the new key (%v)", err)
	}

	// Without the old key, a code it sealed fails the rotation.
	f.create(alice, giftInput(personal))
	if _, err := NewStore(f.db, after, nil).RotateKey(ctx); !errors.Is(err, secret.ErrUnknownKey) {
		t.Errorf("rotation without the old key: %v, want ErrUnknownKey", err)
	}
	if _, err := NewStore(f.db, nil, nil).RotateKey(ctx); !errors.Is(err, ErrNoKey) {
		t.Errorf("rotation without key: %v, want ErrNoKey", err)
	}
}
