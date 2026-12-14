-- Marketplace: merchant storefront profile, products + approval workflow, admin placement.
CREATE TABLE IF NOT EXISTS merchant_storefronts (
    merchant_id uuid PRIMARY KEY REFERENCES merchants(id) ON DELETE CASCADE,
    display_name text NOT NULL DEFAULT '',
    category text NOT NULL DEFAULT '',
    description text NOT NULL DEFAULT '',
    city text NOT NULL DEFAULT '',
    whatsapp text NOT NULL DEFAULT '',
    website_url text NOT NULL DEFAULT '',
    instagram_url text NOT NULL DEFAULT '',
    x_url text NOT NULL DEFAULT '',
    facebook_url text NOT NULL DEFAULT '',
    tiktok_url text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS merchant_marketplace_placements (
    merchant_id uuid PRIMARY KEY REFERENCES merchants(id) ON DELETE CASCADE,
    status text NOT NULL DEFAULT 'not_listed' CHECK (status IN ('not_listed','listed','featured','suspended')),
    featured_rank integer NOT NULL DEFAULT 0,
    featured_section text NOT NULL DEFAULT '',
    badge text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    updated_by uuid REFERENCES admin_users(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS merchant_marketplace_placement_events (
    id bigserial PRIMARY KEY,
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    from_status text NOT NULL DEFAULT '',
    to_status text NOT NULL,
    reason text NOT NULL DEFAULT '',
    actor_email text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS merchant_marketplace_placement_events_merchant_idx
    ON merchant_marketplace_placement_events(merchant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS merchant_products (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    category text NOT NULL DEFAULT '',
    price_kobo bigint NOT NULL DEFAULT 0 CHECK (price_kobo >= 0),
    currency text NOT NULL DEFAULT 'NGN',
    availability text NOT NULL DEFAULT 'in_stock' CHECK (availability IN ('in_stock','out_of_stock')),
    stock_qty integer,
    image_url text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','pending_approval','approved','rejected')),
    rejection_reason text NOT NULL DEFAULT '',
    submitted_at timestamptz,
    reviewed_at timestamptz,
    reviewed_by uuid REFERENCES admin_users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS merchant_products_merchant_idx ON merchant_products(merchant_id, updated_at DESC);
CREATE INDEX IF NOT EXISTS merchant_products_status_idx ON merchant_products(status, updated_at DESC);

CREATE TABLE IF NOT EXISTS merchant_product_events (
    id bigserial PRIMARY KEY,
    product_id uuid NOT NULL REFERENCES merchant_products(id) ON DELETE CASCADE,
    from_status text NOT NULL DEFAULT '',
    to_status text NOT NULL,
    note text NOT NULL DEFAULT '',
    actor_email text NOT NULL DEFAULT '',
    actor_kind text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS merchant_product_events_product_idx ON merchant_product_events(product_id, created_at DESC);
