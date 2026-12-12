-- Web Push: the VAPID key of the instance and the subscriptions of the
-- devices.

-- The VAPID key pair that signs the messages, created at first start. One
-- row: the browsers subscribed with its public key.
CREATE TABLE push_vapid (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    -- The private key, sealed with KARTENN_ENCRYPTION_KEY (internal/secret).
    private_key_enc BLOB NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- A device of a user that receives notifications, while the session that
-- subscribed it lasts: logging out deletes it. A device that another user
-- subscribes again moves to them.
CREATE TABLE push_subs (
    id INTEGER PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- The session of the device's browser (sessions.id_hash).
    session_hash BLOB NOT NULL REFERENCES sessions (id_hash) ON DELETE CASCADE,
    -- The URL of the push service for the device: a capability, never
    -- logged nor shown.
    endpoint TEXT NOT NULL UNIQUE,
    -- The keys that encrypt the messages for the device, sealed with
    -- KARTENN_ENCRYPTION_KEY under a purpose bound to the endpoint.
    p256dh_enc BLOB NOT NULL,
    auth_enc BLOB NOT NULL,
    -- The language of the device's pages when it subscribed, for the texts
    -- of a user without a language setting.
    lang TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    -- The messages the push service refused in a row, since failing_since:
    -- a device failing for 7 days is deleted.
    failures INTEGER NOT NULL DEFAULT 0,
    failing_since TIMESTAMP,
    last_success_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX push_subs_user_id ON push_subs (user_id);
CREATE INDEX push_subs_session_hash ON push_subs (session_hash);
