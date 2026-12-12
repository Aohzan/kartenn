package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Aohzan/kartenn/internal/naming"
)

// goSteps are the parts of migrations that SQL cannot do, by version: each
// runs in the transaction of its migration, after its SQL.
var goSteps = map[int]func(context.Context, *sql.Tx) error{
	6:  brandsFromCards,
	14: hashLogos,
}

// hashLogos fills brands.logo_hash for the logos stored before it.
func hashLogos(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, logo FROM brands WHERE logo IS NOT NULL`)
	if err != nil {
		return err
	}
	hashes := map[int64]string{}
	for rows.Next() {
		var (
			id   int64
			logo []byte
		)
		if err := rows.Scan(&id, &logo); err != nil {
			_ = rows.Close()
			return err
		}
		hashes[id] = naming.LogoHash(logo)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, hash := range hashes {
		if _, err := tx.ExecContext(ctx, `UPDATE brands SET logo_hash = $1 WHERE id = $2`, hash, id); err != nil {
			return fmt.Errorf("hash the logo of brand %d: %w", id, err)
		}
	}
	return nil
}

// brandsFromCards creates a brand per naming.Key of the cards' free-text
// brands, spelled as its oldest card spells it, in the color its cards had
// (naming.DefaultColor), with the barcode format of its latest card that
// has one; then links the cards and drops cards.brand. The brands are
// implicit: deleted with their last card unless someone edits them.
func brandsFromCards(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, brand, barcode_format, created_by, created_at FROM cards ORDER BY id`)
	if err != nil {
		return err
	}
	type brand struct {
		name, format string
		createdBy    sql.NullInt64
		createdAt    time.Time
		cards        []int64
	}
	var (
		keys   []string
		brands = map[string]*brand{}
	)
	for rows.Next() {
		var (
			id           int64
			name, format string
			createdBy    sql.NullInt64
			createdAt    time.Time
		)
		if err := rows.Scan(&id, &name, &format, &createdBy, &createdAt); err != nil {
			_ = rows.Close()
			return err
		}
		key := naming.Key(name)
		b := brands[key]
		if b == nil {
			b = &brand{name: name, format: "none", createdBy: createdBy, createdAt: createdAt}
			brands[key] = b
			keys = append(keys, key)
		}
		if format != "none" {
			b.format = format
		}
		b.cards = append(b.cards, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, key := range keys {
		b := brands[key]
		var id int64
		err := tx.QueryRowContext(ctx, `INSERT INTO brands (name, name_key, color, barcode_format, implicit,
    created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, TRUE, $5, $5, $6, $6) RETURNING id`,
			b.name, key, naming.DefaultColor(b.name), b.format, b.createdBy, b.createdAt).Scan(&id)
		if err != nil {
			return fmt.Errorf("brand %d: %w", len(keys), err)
		}
		for _, card := range b.cards {
			if _, err := tx.ExecContext(ctx, `UPDATE cards SET brand_id = $1 WHERE id = $2`, id, card); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE cards DROP COLUMN brand`)
	return err
}
