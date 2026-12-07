-- A paid data order in processing with a provider reference must be queried, never submitted
-- again, until its result is definitive. The sequence supplies a database-wide
-- unique numeric suffix for the provider's 12-digit request-reference contract.
ALTER TABLE data_orders
    ADD COLUMN IF NOT EXISTS provider_next_check_at timestamptz,
    ADD COLUMN IF NOT EXISTS provider_check_attempts integer NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS data_orders_provider_reconciliation_idx
    ON data_orders(status, provider_next_check_at, updated_at)
    WHERE status IN ('paid', 'processing', 'fulfilling');

CREATE SEQUENCE IF NOT EXISTS data_order_provider_reference_seq
    AS bigint
    MINVALUE 1
    MAXVALUE 99999999
    START WITH 1
    NO CYCLE;
