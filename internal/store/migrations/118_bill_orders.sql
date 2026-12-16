-- Generic Quickteller/Interswitch bill payments (airtime, data, electricity, TV, etc.).
INSERT INTO merchants (slug, name, category, description, active, search_keywords, sort_order)
VALUES ('xego-bills', 'Xego Bills', 'Bills', 'Airtime, data, and bill payments.', true, 'airtime data bills electricity tv betting internet', 6)
ON CONFLICT (slug) DO UPDATE SET
    name = EXCLUDED.name,
    category = EXCLUDED.category,
    description = EXCLUDED.description,
    active = EXCLUDED.active,
    search_keywords = EXCLUDED.search_keywords,
    sort_order = EXCLUDED.sort_order,
    updated_at = now();

CREATE TABLE IF NOT EXISTS bill_orders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    payment_id uuid UNIQUE REFERENCES payments(id) ON DELETE SET NULL,
    channel text NOT NULL DEFAULT 'whatsapp',
    recipient text NOT NULL DEFAULT '',
    category_id integer NOT NULL DEFAULT 0,
    category_name text NOT NULL DEFAULT '',
    biller_id integer NOT NULL DEFAULT 0,
    biller_name text NOT NULL DEFAULT '',
    item_id text NOT NULL DEFAULT '',
    item_name text NOT NULL DEFAULT '',
    payment_code text NOT NULL DEFAULT '',
    customer_id text NOT NULL DEFAULT '',
    customer_name text NOT NULL DEFAULT '',
    amount_kobo bigint NOT NULL CHECK (amount_kobo > 0),
    surcharge_kobo bigint NOT NULL DEFAULT 0 CHECK (surcharge_kobo >= 0),
    total_kobo bigint NOT NULL CHECK (total_kobo > 0),
    currency text NOT NULL DEFAULT 'NGN',
    is_amount_fixed boolean NOT NULL DEFAULT false,
    status text NOT NULL,
    request_code text NOT NULL UNIQUE,
    provider text NOT NULL DEFAULT 'interswitch',
    provider_reference text NOT NULL DEFAULT '',
    provider_token text NOT NULL DEFAULT '',
    failure_reason text NOT NULL DEFAULT '',
    fulfilled_at timestamptz,
    provider_next_check_at timestamptz,
    provider_check_attempts integer NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bill_orders_user_created_idx ON bill_orders(user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS bill_orders_status_idx ON bill_orders(status, updated_at);
CREATE INDEX IF NOT EXISTS bill_orders_payment_idx ON bill_orders(payment_id);
CREATE INDEX IF NOT EXISTS bill_orders_provider_ref_idx ON bill_orders(provider_reference) WHERE provider_reference <> '';
CREATE INDEX IF NOT EXISTS bill_orders_provider_reconciliation_idx
    ON bill_orders(status, provider_next_check_at, updated_at)
    WHERE status IN ('paid', 'processing', 'fulfilling');

CREATE TABLE IF NOT EXISTS bill_order_events (
    id bigserial PRIMARY KEY,
    bill_order_id uuid NOT NULL REFERENCES bill_orders(id) ON DELETE CASCADE,
    from_status text NOT NULL,
    to_status text NOT NULL,
    source text NOT NULL,
    detail jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now()
);
