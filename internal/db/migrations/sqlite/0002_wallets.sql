-- Wallets, their members and the invite links that add members.

CREATE TABLE wallets (
    id INTEGER PRIMARY KEY,
    -- Empty for a personal wallet: the interface names it in the user's language.
    name TEXT NOT NULL,
    personal BOOLEAN NOT NULL DEFAULT FALSE,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (personal OR name <> '')
);

-- One personal wallet per user.
CREATE UNIQUE INDEX wallets_personal ON wallets (created_by) WHERE personal;

CREATE TABLE wallet_members (
    wallet_id INTEGER NOT NULL REFERENCES wallets (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('owner', 'member')),
    joined_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (wallet_id, user_id)
);

CREATE INDEX wallet_members_user_id ON wallet_members (user_id);

CREATE TABLE wallet_invites (
    id INTEGER PRIMARY KEY,
    -- SHA-256 of the invite token: the token itself is never stored.
    token_hash BLOB NOT NULL UNIQUE,
    wallet_id INTEGER NOT NULL REFERENCES wallets (id) ON DELETE CASCADE,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMP NOT NULL,
    used_at TIMESTAMP,
    used_by INTEGER REFERENCES users (id) ON DELETE SET NULL
);

CREATE INDEX wallet_invites_wallet_id ON wallet_invites (wallet_id);
CREATE INDEX wallet_invites_expires_at ON wallet_invites (expires_at);

-- The personal wallet of every existing user; later users get theirs at
-- their first login.
INSERT INTO wallets (name, personal, created_by)
SELECT '', TRUE, id FROM users;

INSERT INTO wallet_members (wallet_id, user_id, role)
SELECT id, created_by, 'owner' FROM wallets WHERE personal;
