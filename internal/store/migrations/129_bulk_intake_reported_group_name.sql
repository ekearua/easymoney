ALTER TABLE bulk_intake_submissions
    ADD COLUMN IF NOT EXISTS reported_group_name text NOT NULL DEFAULT ''
        CHECK (char_length(reported_group_name) <= 120);
