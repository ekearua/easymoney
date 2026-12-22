-- Secure single-use recipient intake links and their staging/cleaning table.
--
-- A merchant owner/records user mints a capability link (only the SHA-256 of
-- the 256-bit random token is stored). The recipient fills the same fields as
-- a recipient record; a successful submission consumes the link atomically in
-- the same transaction as the staging insert. Nothing reaches center_users
-- until the records role promotes a reviewed submission, and promotion leaves
-- the recipient unverified (only an explicit verification makes it payable).
CREATE TABLE IF NOT EXISTS bulk_intake_links (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    created_by uuid,
    created_by_member uuid REFERENCES merchant_members(id) ON DELETE SET NULL,
    token_hash text NOT NULL UNIQUE,
    token_prefix text NOT NULL DEFAULT '',
    label text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'used', 'revoked', 'expired')),
    max_submissions int NOT NULL DEFAULT 1 CHECK (max_submissions > 0),
    submission_count int NOT NULL DEFAULT 0,
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    revoked_at timestamptz,
    revoked_by uuid,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bulk_intake_links_merchant_idx
    ON bulk_intake_links (merchant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS bulk_intake_links_active_idx
    ON bulk_intake_links (expires_at) WHERE status = 'active';

-- Staging/cleaning table. Raw identity numbers and the account number are
-- sealed with the store's data key; bank/geography/display fields mirror the
-- recipient record so promotion needs no client-supplied values.
CREATE TABLE IF NOT EXISTS bulk_intake_submissions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    link_id uuid REFERENCES bulk_intake_links(id) ON DELETE SET NULL,
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    center_id uuid REFERENCES merchant_centers(id) ON DELETE SET NULL,
    phone_e164 text NOT NULL DEFAULT '',
    display_name text NOT NULL DEFAULT '',
    bvn_sealed text NOT NULL DEFAULT '',
    nin_sealed text NOT NULL DEFAULT '',
    vin_sealed text NOT NULL DEFAULT '',
    account_number_sealed text NOT NULL DEFAULT '',
    bank_name text NOT NULL DEFAULT '',
    bank_code text NOT NULL DEFAULT '',
    account_name text NOT NULL DEFAULT '',
    state text NOT NULL DEFAULT '',
    lga text NOT NULL DEFAULT '',
    ward text NOT NULL DEFAULT '',
    polling_unit text NOT NULL DEFAULT '',
    source text NOT NULL DEFAULT 'public_form',
    source_file text NOT NULL DEFAULT '',
    cleaning_status text NOT NULL DEFAULT 'pending'
        CHECK (cleaning_status IN ('pending', 'clean', 'needs_review', 'rejected', 'promoted')),
    cleaning_errors jsonb NOT NULL DEFAULT '[]'::jsonb,
    duplicate_of uuid REFERENCES center_users(id) ON DELETE SET NULL,
    promoted_recipient_id uuid REFERENCES center_users(id) ON DELETE SET NULL,
    reviewed_by_member uuid REFERENCES merchant_members(id) ON DELETE SET NULL,
    reviewed_at timestamptz,
    review_note text NOT NULL DEFAULT '',
    submitted_ip_hash text NOT NULL DEFAULT '',
    submitted_ua_hash text NOT NULL DEFAULT '',
    consent_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_merchant_idx
    ON bulk_intake_submissions (merchant_id, cleaning_status, created_at DESC);
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_phone_idx
    ON bulk_intake_submissions (merchant_id, phone_e164);
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_link_idx
    ON bulk_intake_submissions (link_id);
CREATE INDEX IF NOT EXISTS bulk_intake_submissions_created_idx
    ON bulk_intake_submissions (created_at);
