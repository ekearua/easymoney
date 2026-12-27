-- Short-lived encrypted pending data for two-step intake submission. The
-- recipient confirms their VIN before the link is consumed and the row is
-- staged; no personal data is shown on the confirmation page.
CREATE TABLE IF NOT EXISTS bulk_intake_pending_confirmations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    link_id uuid NOT NULL REFERENCES bulk_intake_links(id) ON DELETE CASCADE,
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    pending_data text NOT NULL,
    attempts int NOT NULL DEFAULT 0,
    max_attempts int NOT NULL DEFAULT 5,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bulk_intake_pending_link_idx
    ON bulk_intake_pending_confirmations (link_id, expires_at);
CREATE INDEX IF NOT EXISTS bulk_intake_pending_expires_idx
    ON bulk_intake_pending_confirmations (expires_at);