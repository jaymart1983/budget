-- migrate:up
-- Per-user account ownership & visibility modes ('full', 'balance_only', 'private')
-- plus full Plaid Integration (Sandbox & Production, 24-month sync cursor, webhooks,
-- pending balance clarity, and encrypted access tokens).

CREATE TABLE IF NOT EXISTS fin.plaid_items (
    id BIGSERIAL PRIMARY KEY,
    owner_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    item_id TEXT NOT NULL UNIQUE,
    access_token_enc TEXT NOT NULL,
    institution_id TEXT NOT NULL DEFAULT '',
    institution_name TEXT NOT NULL DEFAULT '',
    env TEXT NOT NULL DEFAULT 'sandbox'
        CHECK (env IN ('sandbox', 'production')),
    sync_cursor TEXT NOT NULL DEFAULT '',
    last_synced_at TIMESTAMPTZ,
    status TEXT NOT NULL DEFAULT 'active'
        CHECK (status IN ('active', 'needs_reauth', 'error', 'disconnected')),
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_plaid_items_owner ON fin.plaid_items(owner_user_id);
CREATE INDEX IF NOT EXISTS idx_fin_plaid_items_status ON fin.plaid_items(status, env);

COMMENT ON TABLE fin.plaid_items IS 'Connected Plaid Items storing AES-256-GCM encrypted access tokens, sync cursors, and connection health.';
COMMENT ON COLUMN fin.plaid_items.access_token_enc IS 'AES-256-GCM encrypted Plaid access_token; never readable by budget_readonly.';

ALTER TABLE fin.accounts
    ADD COLUMN IF NOT EXISTS owner_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS visibility TEXT NOT NULL DEFAULT 'full'
        CHECK (visibility IN ('full', 'balance_only', 'private')),
    ADD COLUMN IF NOT EXISTS plaid_item_id BIGINT REFERENCES fin.plaid_items(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS plaid_account_id TEXT,
    ADD COLUMN IF NOT EXISTS balance_current NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS balance_available NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS pending_total NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS balance_includes_pending BOOLEAN NOT NULL DEFAULT FALSE;

CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_accounts_plaid_account_id
    ON fin.accounts(plaid_account_id)
    WHERE plaid_account_id IS NOT NULL AND plaid_account_id <> '';

CREATE INDEX IF NOT EXISTS idx_fin_accounts_visibility_owner
    ON fin.accounts(visibility, owner_user_id);

COMMENT ON COLUMN fin.accounts.owner_user_id IS 'Household user who owns this account and controls visibility (full, balance_only, private).';
COMMENT ON COLUMN fin.accounts.visibility IS 'Per-user visibility mode: full (all household users see balance + txs), balance_only (non-owners see balance only, zero txs), private (owner only).';
COMMENT ON COLUMN fin.accounts.pending_total IS 'Sum of absolute pending transaction amounts currently unposted on this account.';
COMMENT ON COLUMN fin.accounts.balance_includes_pending IS 'True when balance_current already includes pending charges; false when pending charges are excluded from posted balance.';

ALTER TABLE fin.transactions
    ADD COLUMN IF NOT EXISTS plaid_transaction_id TEXT,
    ADD COLUMN IF NOT EXISTS plaid_pending_transaction_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_transactions_plaid_tx_id
    ON fin.transactions(plaid_transaction_id)
    WHERE plaid_transaction_id IS NOT NULL AND plaid_transaction_id <> '';

CREATE INDEX IF NOT EXISTS idx_fin_transactions_plaid_pending_id
    ON fin.transactions(plaid_pending_transaction_id)
    WHERE plaid_pending_transaction_id IS NOT NULL AND plaid_pending_transaction_id <> '';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants; keep plaid_items secrets off budget_readonly)
ALTER TABLE fin.plaid_items OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;
REVOKE ALL ON fin.plaid_items FROM budget_readonly;

-- migrate:down
DROP INDEX IF EXISTS idx_fin_transactions_plaid_pending_id;
DROP INDEX IF EXISTS idx_fin_transactions_plaid_tx_id;
ALTER TABLE fin.transactions
    DROP COLUMN IF EXISTS plaid_pending_transaction_id,
    DROP COLUMN IF EXISTS plaid_transaction_id;

DROP INDEX IF EXISTS idx_fin_accounts_visibility_owner;
DROP INDEX IF EXISTS idx_fin_accounts_plaid_account_id;
ALTER TABLE fin.accounts
    DROP COLUMN IF EXISTS balance_includes_pending,
    DROP COLUMN IF EXISTS pending_total,
    DROP COLUMN IF EXISTS balance_available,
    DROP COLUMN IF EXISTS balance_current,
    DROP COLUMN IF EXISTS plaid_account_id,
    DROP COLUMN IF EXISTS plaid_item_id,
    DROP COLUMN IF EXISTS visibility,
    DROP COLUMN IF EXISTS owner_user_id;

DROP TABLE IF EXISTS fin.plaid_items CASCADE;
