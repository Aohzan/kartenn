-- Gift cards, vouchers and loyalty cards, each in one wallet.

CREATE TABLE cards (
    id INTEGER PRIMARY KEY,
    -- RESTRICT: a wallet that holds cards is not deleted (see deletable in
    -- internal/wallet); deleting a user deletes the cards of their personal
    -- wallet and their attachments first.
    wallet_id INTEGER NOT NULL REFERENCES wallets (id) ON DELETE RESTRICT,
    kind TEXT NOT NULL CHECK (kind IN ('gift', 'voucher', 'loyalty')),
    -- Free text until the brands come: a brand_id column will link it.
    brand TEXT NOT NULL CHECK (brand <> ''),
    label TEXT NOT NULL DEFAULT '',
    -- Amounts in cents of currency; NULL for a loyalty card.
    face_value INTEGER CHECK (face_value > 0),
    price_paid INTEGER CHECK (price_paid >= 0),
    currency TEXT NOT NULL DEFAULT 'EUR',
    -- The last day the card is valid, in KARTENN_TIMEZONE.
    expires_on DATE,
    -- Encrypted with KARTENN_ENCRYPTION_KEY (internal/secret).
    number_enc BLOB,
    -- The last 4 characters of the number, for lists and search.
    number_last4 TEXT NOT NULL DEFAULT '',
    -- HMAC of the normalized number, to find duplicates.
    number_hmac BLOB,
    pin_enc BLOB,
    barcode_format TEXT NOT NULL DEFAULT 'none',
    -- NULL: the barcode encodes the number.
    barcode_value_enc BLOB,
    notes TEXT NOT NULL DEFAULT '',
    archived_at TIMESTAMP,
    -- Incremented by every change, so that two members editing the same
    -- card get a conflict instead of a silent overwrite.
    version INTEGER NOT NULL DEFAULT 1,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (kind <> 'loyalty' OR (face_value IS NULL AND price_paid IS NULL))
);

CREATE INDEX cards_wallet_id ON cards (wallet_id);
CREATE INDEX cards_number_hmac ON cards (number_hmac);
