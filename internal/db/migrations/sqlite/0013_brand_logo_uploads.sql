-- The uploads prepared through the MCP server also bring brand logos:
-- an upload is for a card or for a brand, never both. SQLite cannot make
-- a column nullable: the table is built again.

CREATE TABLE api_uploads_new (
    id INTEGER PRIMARY KEY,
    key_id INTEGER NOT NULL REFERENCES api_keys (id) ON DELETE CASCADE,
    card_id INTEGER REFERENCES cards (id) ON DELETE CASCADE,
    brand_id INTEGER REFERENCES brands (id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    expires_at TIMESTAMP NOT NULL,
    -- When a file was received with it: it works once.
    used_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    CHECK ((card_id IS NULL) <> (brand_id IS NULL))
);

INSERT INTO api_uploads_new (id, key_id, card_id, token_hash, expires_at, used_at, created_at)
SELECT id, key_id, card_id, token_hash, expires_at, used_at, created_at FROM api_uploads;

DROP TABLE api_uploads;
ALTER TABLE api_uploads_new RENAME TO api_uploads;

CREATE INDEX api_uploads_key_id ON api_uploads (key_id);
CREATE INDEX api_uploads_card_id ON api_uploads (card_id);
CREATE INDEX api_uploads_brand_id ON api_uploads (brand_id);
