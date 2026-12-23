-- Snapshot resolved bank details on bulk batch items so payouts use the bank
-- details captured at draft time instead of re-reading the recipient record.
ALTER TABLE bulk_batch_items
    ADD COLUMN IF NOT EXISTS bank_code text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS bank_name text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS account_number text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS account_name text NOT NULL DEFAULT '';