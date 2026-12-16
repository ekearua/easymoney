-- Reusable bill payments. Only stable identity is stored: no provider token
-- and no amount snapshot, because every repayment re-fetches the live item,
-- amount, and surcharge before a customer confirms payment.
CREATE TABLE IF NOT EXISTS saved_bill_payments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider text NOT NULL DEFAULT 'interswitch',
    category_id integer NOT NULL DEFAULT 0,
    category_name text NOT NULL DEFAULT '',
    biller_id integer NOT NULL DEFAULT 0,
    biller_name text NOT NULL DEFAULT '',
    item_id text NOT NULL DEFAULT '',
    item_name text NOT NULL DEFAULT '',
    payment_code text NOT NULL DEFAULT '',
    customer_id text NOT NULL,
    customer_name text NOT NULL DEFAULT '',
    customer_field text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS saved_bill_payments_user_bill_key
    ON saved_bill_payments (user_id, provider, payment_code, lower(customer_id));
CREATE INDEX IF NOT EXISTS saved_bill_payments_user_updated_idx
    ON saved_bill_payments (user_id, updated_at DESC);
