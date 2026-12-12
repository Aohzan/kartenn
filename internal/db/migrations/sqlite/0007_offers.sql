-- Providers that sell cards at a discount, and their offers on brands, as
-- users enter them by hand: shared by the whole instance.

CREATE TABLE providers (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL CHECK (name <> ''),
    -- naming.Key of the name, computed by Go, as brands.name_key.
    name_key TEXT NOT NULL CHECK (name_key <> ''),
    -- The provider's site, empty when unknown.
    url TEXT NOT NULL DEFAULT '',
    -- Free text: the fees and the limits (yearly cap...) of the provider.
    fees TEXT NOT NULL DEFAULT '',
    limits TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL DEFAULT 1,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    updated_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX providers_name_key ON providers (name_key);

CREATE TABLE offers (
    id INTEGER PRIMARY KEY,
    -- RESTRICT: a brand or a provider with offers is not deleted.
    provider_id INTEGER NOT NULL REFERENCES providers (id) ON DELETE RESTRICT,
    brand_id INTEGER NOT NULL REFERENCES brands (id) ON DELETE RESTRICT,
    -- In thousandths of the face value: 75 for 7.5 %.
    discount INTEGER NOT NULL CHECK (discount >= 0 AND discount < 1000),
    -- Added to the price of each card, in cents.
    fee INTEGER NOT NULL DEFAULT 0 CHECK (fee >= 0),
    -- The face values the provider sells, in cents; NULL without a bound.
    min_amount INTEGER CHECK (min_amount > 0),
    max_amount INTEGER CHECK (max_amount > 0),
    notes TEXT NOT NULL DEFAULT '',
    -- The day a user last checked the offer on the provider's site.
    checked_on DATE NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    created_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    updated_by INTEGER REFERENCES users (id) ON DELETE SET NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (provider_id, brand_id),
    CHECK (min_amount IS NULL OR max_amount IS NULL OR min_amount <= max_amount)
);

CREATE INDEX offers_brand_id ON offers (brand_id);
