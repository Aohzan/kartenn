-- The uploads prepared through the MCP server.

-- A single-use URL to upload a file to a card without the file going
-- through the assistant: only the SHA-256 of its token is stored.
CREATE TABLE api_uploads (
    id INTEGER PRIMARY KEY,
    key_id INTEGER NOT NULL REFERENCES api_keys (id) ON DELETE CASCADE,
    card_id INTEGER NOT NULL REFERENCES cards (id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    expires_at TIMESTAMP NOT NULL,
    -- When a file was received with it: it works once.
    used_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX api_uploads_key_id ON api_uploads (key_id);
CREATE INDEX api_uploads_card_id ON api_uploads (card_id);
