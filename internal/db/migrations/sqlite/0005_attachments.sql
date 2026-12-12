-- Files of the cards (the PDF of an e-card, a photo of a ticket). The
-- content is encrypted in KARTENN_DATA_DIR/attachments/<id>, not here.

CREATE TABLE attachments (
    -- AUTOINCREMENT: an id is never reused, so the file of a deleted
    -- attachment, removed after the commit, is never a new one's.
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    card_id INTEGER NOT NULL REFERENCES cards (id) ON DELETE CASCADE,
    -- The name of the uploaded file, cleaned.
    name TEXT NOT NULL CHECK (name <> ''),
    -- The media type sniffed from the content, never the client's.
    type TEXT NOT NULL,
    size INTEGER NOT NULL CHECK (size > 0),
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX attachments_card_id ON attachments (card_id);
