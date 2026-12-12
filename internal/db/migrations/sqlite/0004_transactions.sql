-- Spending on gift cards, and vouchers marked as used.

CREATE TABLE transactions (
    id INTEGER PRIMARY KEY,
    card_id INTEGER NOT NULL REFERENCES cards (id) ON DELETE CASCADE,
    -- What was spent, in cents of the card's currency.
    amount INTEGER NOT NULL CHECK (amount > 0),
    -- The day of the spending, in KARTENN_TIMEZONE.
    occurred_on DATE NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX transactions_card_id ON transactions (card_id);

-- When a voucher was used; NULL while it is not.
ALTER TABLE cards ADD COLUMN used_at TIMESTAMP;
