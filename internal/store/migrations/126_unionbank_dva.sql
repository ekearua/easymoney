-- Union Bank VAS dynamic virtual accounts share the payment-scoped DVA
-- instruction table with Interswitch. Store the originating provider and the
-- Union Bank webhook external/session reference explicitly so reconciliation
-- and webhook dispatch never cross wires between providers.
ALTER TABLE virtual_account_instructions
    ADD COLUMN IF NOT EXISTS provider text NOT NULL DEFAULT 'interswitch',
    ADD COLUMN IF NOT EXISTS external_reference text NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_virtual_account_instructions_provider_account
    ON virtual_account_instructions(provider, account_number);
