-- Add deterministic blind indexes to the intake staging table so duplicate
-- recipients can be detected by BVN/NIN/VIN, not just phone number.
ALTER TABLE bulk_intake_submissions
    ADD COLUMN IF NOT EXISTS bvn_index text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS nin_index text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS vin_index text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS bulk_intake_submissions_bvn_idx
    ON bulk_intake_submissions (merchant_id, bvn_index) WHERE bvn_index <> '';
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_nin_idx
    ON bulk_intake_submissions (merchant_id, nin_index) WHERE nin_index <> '';
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_vin_idx
    ON bulk_intake_submissions (merchant_id, vin_index) WHERE vin_index <> '';

-- One submission per phone per shared link: a link may be reused by many
-- individuals, but the same phone cannot submit twice to the same link.
CREATE UNIQUE INDEX IF NOT EXISTS bulk_intake_submissions_link_phone_uidx
    ON bulk_intake_submissions (link_id, phone_e164)
    WHERE link_id IS NOT NULL AND cleaning_status <> 'rejected';