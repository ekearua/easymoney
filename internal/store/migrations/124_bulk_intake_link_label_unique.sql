-- Deduplicate any existing labels before enforcing uniqueness.
WITH ranked AS (
    SELECT id,
           row_number() OVER (
               PARTITION BY merchant_id, lower(trim(label))
               ORDER BY created_at, id
           ) AS rn
    FROM bulk_intake_links
    WHERE trim(label) <> ''
)
UPDATE bulk_intake_links AS l
SET label = l.label || ' (' || r.rn || ')'
FROM ranked AS r
WHERE l.id = r.id AND r.rn > 1;

-- One intake link title per merchant.
CREATE UNIQUE INDEX IF NOT EXISTS bulk_intake_links_merchant_label_uidx
    ON bulk_intake_links (merchant_id, lower(trim(label)))
    WHERE trim(label) <> '';