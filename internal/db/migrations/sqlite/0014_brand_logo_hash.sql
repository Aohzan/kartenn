-- The URL of a brand's logo names it by a hash of its content
-- (naming.LogoHash), not by the brand's version: SQLite gives a deleted
-- brand's id again, and versions start again at 1, so the URL of a new
-- logo could be that of a deleted brand's logo, which browsers keep a
-- year. Empty without a logo; Go fills it for the logos already stored
-- (steps.go).
ALTER TABLE brands ADD COLUMN logo_hash TEXT NOT NULL DEFAULT '';
