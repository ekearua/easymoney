-- One intake link title per merchant.
CREATE UNIQUE INDEX IF NOT EXISTS bulk_intake_links_merchant_label_uidx
    ON bulk_intake_links (merchant_id, lower(trim(label)))
    WHERE trim(label) <> '';