-- Group-leader portal: merchant-scoped identities created only through a
-- single-use merchant invite, plus their hashed session tokens. A leader owns
-- exactly one merchant_recipient_groups row via leader_id; that group is the
-- sole scope for the leader's recipient and payment-status page.

CREATE TABLE IF NOT EXISTS group_leader_invites (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    label text NOT NULL DEFAULT '' CHECK (length(label) <= 120),
    expires_at timestamptz NOT NULL,
    used_at timestamptz,
    used_by_leader_id uuid,
    revoked_at timestamptz,
    created_by uuid,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS group_leader_invites_merchant_idx
    ON group_leader_invites (merchant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS group_leader_invites_expires_idx
    ON group_leader_invites (expires_at) WHERE used_at IS NULL AND revoked_at IS NULL;

CREATE TABLE IF NOT EXISTS group_leaders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    merchant_id uuid NOT NULL REFERENCES merchants(id) ON DELETE CASCADE,
    invite_id uuid REFERENCES group_leader_invites(id) ON DELETE SET NULL,
    name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    login text NOT NULL CHECK (length(btrim(login)) BETWEEN 3 AND 254),
    password_hash text NOT NULL,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS group_leaders_login_uidx
    ON group_leaders (lower(btrim(login)));
CREATE INDEX IF NOT EXISTS group_leaders_merchant_idx
    ON group_leaders (merchant_id);

ALTER TABLE group_leader_invites
    ADD CONSTRAINT group_leader_invites_used_by_fk
    FOREIGN KEY (used_by_leader_id) REFERENCES group_leaders(id) ON DELETE SET NULL;

ALTER TABLE merchant_recipient_groups
    ADD COLUMN IF NOT EXISTS leader_id uuid;
CREATE UNIQUE INDEX IF NOT EXISTS merchant_recipient_groups_leader_uidx
    ON merchant_recipient_groups (leader_id) WHERE leader_id IS NOT NULL;
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'merchant_recipient_groups_leader_fk') THEN
        ALTER TABLE merchant_recipient_groups
            ADD CONSTRAINT merchant_recipient_groups_leader_fk
            FOREIGN KEY (leader_id) REFERENCES group_leaders(id) ON DELETE SET NULL;
    END IF;
END $$;

-- Only the token hash is stored; the CSRF token is sealed at rest, mirroring
-- merchant_sessions and agent_sessions.
CREATE TABLE IF NOT EXISTS group_leader_sessions (
    token_hash bytea PRIMARY KEY,
    group_leader_id uuid NOT NULL REFERENCES group_leaders(id) ON DELETE CASCADE,
    csrf_token text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS group_leader_sessions_leader_idx
    ON group_leader_sessions (group_leader_id);
