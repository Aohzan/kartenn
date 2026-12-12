package apikey

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

// card creates a card in a wallet of the user, with SQL: the package knows
// no card store.
func (f *fixture) card(userID int64) int64 {
	f.t.Helper()
	ctx := f.t.Context()
	var wallet, card int64
	if err := f.db.QueryRowContext(ctx, "INSERT INTO wallets (name, personal, created_by) VALUES ('', TRUE, $1) RETURNING id", userID).
		Scan(&wallet); err != nil {
		f.t.Fatal(err)
	}
	if err := f.db.QueryRowContext(ctx, "INSERT INTO cards (wallet_id, kind, label) VALUES ($1, 'voucher', 'test') RETURNING id", wallet).
		Scan(&card); err != nil {
		f.t.Fatal(err)
	}
	return card
}

func TestUploadIsClaimedOnce(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, _ := f.create(alice, "assistant", true)
	cardID := f.card(alice)
	token, expires, err := f.store.PrepareUpload(t.Context(), k.ID, cardID)
	if err != nil {
		t.Fatal(err)
	}
	if !expires.Equal(f.now.Add(UploadTTL)) {
		t.Errorf("expires = %v", expires)
	}
	var stored []byte
	if err := f.db.QueryRowContext(t.Context(), "SELECT token_hash FROM api_uploads").Scan(&stored); err != nil || string(stored) == token {
		t.Errorf("stored %q, %v", stored, err)
	}

	u, err := f.store.ClaimUpload(t.Context(), token)
	if err != nil || u.KeyID != k.ID || u.UserID != alice || u.CardID != cardID || u.BrandID != 0 {
		t.Fatalf("ClaimUpload = %+v, %v", u, err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), token); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("second claim: %v", err)
	}
	if err := f.store.ReleaseUpload(t.Context(), u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), token); err != nil {
		t.Errorf("claim after release: %v", err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), "AAAAAAAAAAAAAAAAAAAAAAAAAA"); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("unknown token: %v", err)
	}
}

func TestLogoUpload(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, _ := f.create(alice, "assistant", true)
	var brand int64
	if err := f.db.QueryRowContext(t.Context(), "INSERT INTO brands (name, name_key, color) VALUES ('Ikea', 'ikea', '#0058a3') RETURNING id").
		Scan(&brand); err != nil {
		t.Fatal(err)
	}
	token, _, err := f.store.PrepareLogoUpload(t.Context(), k.ID, brand)
	if err != nil {
		t.Fatal(err)
	}
	u, err := f.store.ClaimUpload(t.Context(), token)
	if err != nil || u.BrandID != brand || u.CardID != 0 || u.UserID != alice {
		t.Fatalf("ClaimUpload = %+v, %v", u, err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), token); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("second claim: %v", err)
	}
	// An upload is for a card or a brand, not both nor none.
	for _, ids := range [][2]any{{nil, nil}, {f.card(alice), brand}} {
		if _, err := f.db.ExecContext(t.Context(), `INSERT INTO api_uploads (key_id, card_id, brand_id, token_hash, expires_at, created_at)
VALUES ($1, $2, $3, $4, $5, $5)`, k.ID, ids[0], ids[1], []byte(fmt.Sprint(ids)), f.now); err == nil {
			t.Errorf("upload for %v stored", ids)
		}
	}
	// Deleting the brand drops its uploads.
	if _, err := f.db.ExecContext(t.Context(), "DELETE FROM brands WHERE id = $1", brand); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM api_uploads").Scan(&n); err != nil || n != 0 {
		t.Errorf("uploads left: %d, %v", n, err)
	}
}

func TestUploadExpiresAndFollowsItsKey(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, _ := f.create(alice, "assistant", true)
	cardID := f.card(alice)
	prepare := func() string {
		token, _, err := f.store.PrepareUpload(t.Context(), k.ID, cardID)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	expired := prepare()
	f.now = f.now.Add(UploadTTL)
	if _, err := f.store.ClaimUpload(t.Context(), expired); !errors.Is(err, ErrUploadExpired) {
		t.Errorf("expired: %v", err)
	}
	f.now = f.now.Add(1)
	fresh := prepare()
	if _, err := f.store.ClaimUpload(t.Context(), expired); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("expired upload not dropped: %v", err)
	}

	if _, err := f.db.ExecContext(t.Context(), "UPDATE users SET disabled_at = $1 WHERE id = $2", f.now, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), fresh); !errors.Is(err, ErrUploadForbidden) {
		t.Errorf("disabled user: %v", err)
	}
	if _, err := f.db.ExecContext(t.Context(), "UPDATE users SET disabled_at = NULL WHERE id = $1", alice); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Revoke(t.Context(), alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ClaimUpload(t.Context(), fresh); !errors.Is(err, ErrUploadForbidden) {
		t.Errorf("revoked key: %v", err)
	}
}

func TestConcurrentClaimsOfAnUpload(t *testing.T) {
	f := newFixture(t)
	alice := f.user("alice")
	k, _ := f.create(alice, "assistant", true)
	token, _, err := f.store.PrepareUpload(t.Context(), k.ID, f.card(alice))
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := f.store.ClaimUpload(t.Context(), token)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	claimed := 0
	for err := range errs {
		switch {
		case err == nil:
			claimed++
		case !errors.Is(err, ErrUploadNotFound):
			t.Errorf("concurrent claim: %v", err)
		}
	}
	if claimed != 1 {
		t.Errorf("%d claims, want 1", claimed)
	}
}
