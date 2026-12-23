-- Merchant-owned group labels for recipient records and public intake.
CREATE TABLE IF NOT EXISTS merchant_recipient_groups (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    title text NOT NULL CHECK (length(btrim(title)) BETWEEN 1 AND 120),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS merchant_recipient_groups_title_uidx
    ON merchant_recipient_groups (merchant_id, lower(btrim(title)));
CREATE INDEX IF NOT EXISTS merchant_recipient_groups_merchant_idx
    ON merchant_recipient_groups (merchant_id, lower(title));

ALTER TABLE center_users
    ADD COLUMN IF NOT EXISTS group_id uuid REFERENCES merchant_recipient_groups(id) ON DELETE SET NULL;
ALTER TABLE bulk_intake_submissions
    ADD COLUMN IF NOT EXISTS group_id uuid REFERENCES merchant_recipient_groups(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS center_users_group_idx
    ON center_users (merchant_id, group_id) WHERE group_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_group_idx
    ON bulk_intake_submissions (merchant_id, group_id) WHERE group_id IS NOT NULL;
