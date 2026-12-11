-- Users and their login sessions.

CREATE TABLE users (
    id INTEGER PRIMARY KEY,
    email TEXT,
    name TEXT NOT NULL,
    -- NULL: the language comes from the browser.
    locale TEXT,
    -- Set for OIDC accounts, NULL for the passkey accounts of phase 2.
    oidc_issuer TEXT,
    oidc_sub TEXT,
    is_admin BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    disabled_at TIMESTAMP,
    UNIQUE (oidc_issuer, oidc_sub),
    CHECK ((oidc_issuer IS NULL) = (oidc_sub IS NULL))
);

CREATE TABLE sessions (
    -- SHA-256 of the session token: the token itself is never stored.
    id_hash BLOB PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at TIMESTAMP NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX sessions_user_id ON sessions (user_id);
CREATE INDEX sessions_expires_at ON sessions (expires_at);
