-- Cross-platform linking code: a logged-in account can show a one-time code,
-- and another account/channel can enter it to merge into the showing account.
-- This supports users who onboarded on non-WhatsApp channels (no WA anchor).

CREATE TABLE IF NOT EXISTS user_link_codes (
	id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
	user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	channel      text NOT NULL,
	code_hash    bytea NOT NULL,
	code_lookup  text NOT NULL,
	attempts     integer NOT NULL DEFAULT 0,
	consumed_at  timestamptz,
	expires_at   timestamptz NOT NULL,
	created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_user_link_codes_lookup
	ON user_link_codes(code_lookup, consumed_at);
CREATE INDEX IF NOT EXISTS idx_user_link_codes_user_active
	ON user_link_codes(user_id, consumed_at);
