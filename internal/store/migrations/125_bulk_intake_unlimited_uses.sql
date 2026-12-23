-- Allow unlimited-use intake links (max_submissions = 0).
ALTER TABLE bulk_intake_links
    DROP CONSTRAINT IF EXISTS bulk_intake_links_max_submissions_check;
ALTER TABLE bulk_intake_links
    ADD CONSTRAINT bulk_intake_links_max_submissions_check
    CHECK (max_submissions >= 0);