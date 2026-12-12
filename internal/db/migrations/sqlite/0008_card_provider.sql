-- The provider a card was bought from, NULL when unknown or none.

-- RESTRICT: a provider with cards is not deleted.
ALTER TABLE cards ADD COLUMN provider_id INTEGER REFERENCES providers (id) ON DELETE RESTRICT;

CREATE INDEX cards_provider_id ON cards (provider_id);
