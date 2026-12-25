-- Open campaign links use readable slugs scoped by merchant. Legacy hashed
-- tokens remain available for links already distributed before this change.
ALTER TABLE bulk_intake_links
    ADD COLUMN IF NOT EXISTS public_slug text;

DO $$
DECLARE
    intake_link record;
    base_slug text;
    candidate_slug text;
    suffix integer;
BEGIN
    FOR intake_link IN
        SELECT id, merchant_id, label, public_slug
        FROM bulk_intake_links
        ORDER BY merchant_id, created_at, id
    LOOP
        IF coalesce(intake_link.public_slug, '') <> '' THEN
            CONTINUE;
        END IF;

        base_slug := trim(both '-' FROM regexp_replace(
            lower(btrim(intake_link.label)), '[^a-z0-9]+', '-', 'g'
        ));
        IF base_slug = '' THEN
            base_slug := 'intake';
        END IF;
        candidate_slug := base_slug;
        suffix := 2;

        LOOP
            UPDATE bulk_intake_links AS link
            SET public_slug = candidate_slug
            WHERE link.id = intake_link.id
              AND NOT EXISTS (
                  SELECT 1
                  FROM bulk_intake_links AS existing
                  WHERE existing.merchant_id = intake_link.merchant_id
                    AND existing.public_slug = candidate_slug
                    AND existing.id <> intake_link.id
              );
            EXIT WHEN FOUND;

            candidate_slug := base_slug || '-' || suffix::text;
            suffix := suffix + 1;
            IF suffix > 100000 THEN
                RAISE EXCEPTION 'could not allocate intake public slug for link %', intake_link.id;
            END IF;
        END LOOP;
    END LOOP;
END;
$$;

CREATE UNIQUE INDEX IF NOT EXISTS bulk_intake_links_merchant_public_slug_uidx
    ON bulk_intake_links (merchant_id, public_slug);
