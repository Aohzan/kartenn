-- API keys of the users, for the MCP server, and the log of their calls.

-- A key reads ktn_<prefix>_<secret>: the prefix finds the row, only the
-- SHA-256 of the secret is stored. A revoked key keeps its row for the log.
CREATE TABLE api_keys (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name <> ''),
    prefix TEXT NOT NULL UNIQUE,
    secret_hash BLOB NOT NULL,
    -- Read-only unless allowed to write.
    can_write BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL,
    last_used_at TIMESTAMP,
    revoked_at TIMESTAMP
);

CREATE INDEX api_keys_user_id ON api_keys (user_id);

-- A call made with a key: never its arguments, which may hold codes.
CREATE TABLE api_call_log (
    id INTEGER PRIMARY KEY,
    key_id INTEGER NOT NULL REFERENCES api_keys (id) ON DELETE CASCADE,
    tool TEXT NOT NULL,
    -- The card the call was about, NULL for none or once deleted.
    card_id INTEGER REFERENCES cards (id) ON DELETE SET NULL,
    -- 'ok', 'preview' (a destructive tool called without confirm),
    -- 'denied' (a read-only key on a write tool) or 'error'.
    outcome TEXT NOT NULL CHECK (outcome IN ('ok', 'preview', 'denied', 'error')),
    -- The message of the error, which never holds a code.
    error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL
);

CREATE INDEX api_call_log_key_id ON api_call_log (key_id, created_at);
