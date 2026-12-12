package apikey

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// UploadTTL is how long the URL of an upload stays valid.
const UploadTTL = 15 * time.Minute

var (
	// ErrUploadNotFound means that the token of an upload is unknown, or
	// that a file was received with it already.
	ErrUploadNotFound = errors.New("unknown or used upload")
	// ErrUploadExpired means that the upload is older than UploadTTL.
	ErrUploadExpired = errors.New("expired upload")
	// ErrUploadForbidden means that the key that prepared the upload can
	// no longer write: revoked, read-only now, or its user disabled.
	ErrUploadForbidden = errors.New("the key of the upload can no longer write")
)

// Upload is a file awaited for a card or a brand logo, prepared by a key:
// its token is the only credential of the request that brings the file.
type Upload struct {
	ID     int64
	KeyID  int64
	UserID int64
	// CardID is the card of an attachment, BrandID the brand of a logo:
	// one of them only is set.
	CardID, BrandID int64
}

// PrepareUpload prepares the upload of a file to a card with a key, and
// returns its token, which is never readable again, and its expiry. The
// caller checks that the key's user may attach files to the card. It also
// drops the expired uploads.
func (s *Store) PrepareUpload(ctx context.Context, keyID, cardID int64) (string, time.Time, error) {
	return s.prepare(ctx, keyID, cardID, nil)
}

// PrepareLogoUpload prepares the upload of the logo of a brand with a key,
// as PrepareUpload does for a card.
func (s *Store) PrepareLogoUpload(ctx context.Context, keyID, brandID int64) (string, time.Time, error) {
	return s.prepare(ctx, keyID, nil, brandID)
}

func (s *Store) prepare(ctx context.Context, keyID int64, cardID, brandID any) (string, time.Time, error) {
	now := s.now().UTC()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM api_uploads WHERE expires_at < $1", now); err != nil {
		return "", time.Time{}, fmt.Errorf("drop expired uploads: %w", err)
	}
	token, expires := rand.Text(), now.Add(UploadTTL)
	if _, err := s.db.ExecContext(ctx,
		"INSERT INTO api_uploads (key_id, card_id, brand_id, token_hash, expires_at, created_at) VALUES ($1, $2, $3, $4, $5, $6)",
		keyID, cardID, brandID, hashSecret(token), expires, now); err != nil {
		return "", time.Time{}, fmt.Errorf("prepare upload: %w", err)
	}
	return token, expires, nil
}

// ClaimUpload takes the upload of a token for the file being received: a
// second request with the token gets ErrUploadNotFound, until
// ReleaseUpload gives the upload back. It fails with ErrUploadExpired and
// ErrUploadForbidden too. One UPDATE claims it, so that concurrent
// requests find it used.
func (s *Store) ClaimUpload(ctx context.Context, token string) (Upload, error) {
	now := s.now().UTC()
	hash := hashSecret(token)
	var (
		u           Upload
		card, brand sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `UPDATE api_uploads SET used_at = $1
WHERE token_hash = $2 AND used_at IS NULL AND expires_at > $1
RETURNING id, key_id, card_id, brand_id`, now, hash).Scan(&u.ID, &u.KeyID, &card, &brand)
	u.CardID, u.BrandID = card.Int64, brand.Int64
	if errors.Is(err, sql.ErrNoRows) {
		// Used, expired or unknown.
		var used sql.NullTime
		err := s.db.QueryRowContext(ctx, "SELECT used_at FROM api_uploads WHERE token_hash = $1", hash).Scan(&used)
		switch {
		case errors.Is(err, sql.ErrNoRows) || err == nil && used.Valid:
			return Upload{}, ErrUploadNotFound
		case err != nil:
			return Upload{}, fmt.Errorf("read upload: %w", err)
		}
		return Upload{}, ErrUploadExpired
	}
	if err != nil {
		return Upload{}, fmt.Errorf("claim upload: %w", err)
	}
	var (
		revoked, disabled sql.NullTime
		canWrite          bool
	)
	if err := s.db.QueryRowContext(ctx, `SELECT k.user_id, k.revoked_at, k.can_write, us.disabled_at
FROM api_keys k JOIN users us ON us.id = k.user_id WHERE k.id = $1`, u.KeyID).
		Scan(&u.UserID, &revoked, &canWrite, &disabled); err != nil {
		return Upload{}, errors.Join(fmt.Errorf("read upload key: %w", err), s.ReleaseUpload(ctx, u.ID))
	}
	if revoked.Valid || !canWrite || disabled.Valid {
		if err := s.ReleaseUpload(ctx, u.ID); err != nil {
			return Upload{}, err
		}
		return Upload{}, ErrUploadForbidden
	}
	return u, nil
}

// ReleaseUpload gives back an upload whose file was refused, so that the
// client may send another one with the same token before it expires.
func (s *Store) ReleaseUpload(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE api_uploads SET used_at = NULL WHERE id = $1", id); err != nil {
		return fmt.Errorf("release upload: %w", err)
	}
	return nil
}
