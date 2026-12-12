package card

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Aohzan/kartenn/internal/secret"
)

// Rotation tells what RotateKey did.
type Rotation struct {
	// Codes counts the codes sealed again with the current key.
	Codes int
	// Numbers counts the HMACs of numbers computed again.
	Numbers int
	// Files counts the attachments sealed again.
	Files int
}

// purposes are the purposes of the code columns, which codePurpose binds
// to their card.
var purposes = map[string]string{
	"number_enc":        purposeNumber,
	"pin_enc":           purposePIN,
	"barcode_value_enc": purposeBarcode,
}

// RotateKey seals again with the current key every code that an older key
// of the keyring sealed, and computes the HMAC of every number under the
// current key, in one transaction; then the attachments, one file at a
// time. Afterwards the old keys may go. A code sealed by a key the keyring
// does not hold fails it all; run again, it goes on where it stopped.
func (s *Store) RotateKey(ctx context.Context) (Rotation, error) {
	if s.keys == nil {
		return Rotation{}, ErrNoKey
	}
	var r Rotation
	err := s.tx(ctx, func(tx *sql.Tx) error {
		type change struct {
			id     int64
			column string
			enc    []byte
		}
		var changes []change
		numbers := map[int64][]byte{}
		// Read everything first: the rows stay closed while writing.
		err := s.eachCode(ctx, tx, func(id int64, column string, enc []byte) error {
			keyID, _ := secret.KeyOf(enc)
			if keyID == s.keys.Current() && column != "number_enc" {
				return nil
			}
			plain, err := s.keys.Open(codePurpose(purposes[column], id), enc)
			if err != nil {
				return fmt.Errorf("card %d, %s: %w", id, column, err)
			}
			if column == "number_enc" {
				numbers[id] = s.keys.MAC([]byte(Normalize(string(plain))))
			}
			if keyID != s.keys.Current() {
				changes = append(changes, change{id, column, s.keys.Seal(codePurpose(purposes[column], id), plain)})
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, c := range changes {
			// The column comes from purposes, never from the input.
			if _, err := tx.ExecContext(ctx, "UPDATE cards SET "+c.column+" = $1 WHERE id = $2", c.enc, c.id); err != nil { //nolint:gosec // G202: a known column
				return fmt.Errorf("card %d: %w", c.id, err)
			}
		}
		for id, mac := range numbers {
			if _, err := tx.ExecContext(ctx, "UPDATE cards SET number_hmac = $1 WHERE id = $2", mac, id); err != nil {
				return fmt.Errorf("card %d: %w", id, err)
			}
		}
		r = Rotation{Codes: len(changes), Numbers: len(numbers)}
		return nil
	})
	if err != nil {
		return r, err
	}
	r.Files, err = s.rotateFiles(ctx)
	return r, err
}
