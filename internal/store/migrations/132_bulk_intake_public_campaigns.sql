-- New open campaigns use the merchant/title slug route and don't need a secret
-- token. Preserve hashes for already-issued legacy token links.
ALTER TABLE bulk_intake_links
    ALTER COLUMN token_hash DROP NOT NULL;
