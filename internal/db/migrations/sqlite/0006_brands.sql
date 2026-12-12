-- Brands, shared by the whole instance: a card links to its brand instead
-- of naming it in free text. The Go step of this migration (steps.go)
-- creates the brands of the existing cards, links them and drops
-- cards.brand.

CREATE TABLE brands (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL CHECK (name <> ''),
    -- naming.Key of the name, computed by Go: one brand per name, whatever
    -- its case, normalization and inner spaces.
    name_key TEXT NOT NULL CHECK (name_key <> ''),
    -- The background of the brand's cards, '#rrggbb'.
    color TEXT NOT NULL,
    -- The barcode format the card form proposes for the brand.
    barcode_format TEXT NOT NULL DEFAULT 'none',
    -- A PNG or JPEG image, its type sniffed from the content.
    logo BLOB,
    logo_type TEXT NOT NULL DEFAULT '',
    -- Created by a card, never edited: deleted with its last card.
    implicit BOOLEAN NOT NULL DEFAULT FALSE,
    -- Incremented by every change: edits of an older version conflict, and
    -- the URL of the logo changes with it.
    version INTEGER NOT NULL DEFAULT 1,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    updated_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK ((logo IS NULL) = (logo_type = ''))
);

CREATE UNIQUE INDEX brands_name_key ON brands (name_key);

-- NULL is refused by the code, not by the column: SQLite adds a column NOT
-- NULL only with a default, and rebuilding the table would delete the
-- transactions and attachments of every card (ON DELETE CASCADE).
-- RESTRICT: a brand with cards is not deleted.
ALTER TABLE cards ADD COLUMN brand_id INTEGER REFERENCES brands (id) ON DELETE RESTRICT;

CREATE INDEX cards_brand_id ON cards (brand_id);
