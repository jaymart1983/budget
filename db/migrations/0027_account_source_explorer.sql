-- migrate:up
-- Unified SimpleFIN + Plaid Account Data Explorer:
-- Stores per-source account balance snapshots and raw pulled transactions for
-- side-by-side comparison on a single unified fin.accounts record.

CREATE TABLE IF NOT EXISTS fin.account_source_snapshots (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    source TEXT NOT NULL CHECK (source IN ('simplefin', 'plaid')),
    external_account_id TEXT NOT NULL DEFAULT '',
    institution_name TEXT NOT NULL DEFAULT '',
    account_name TEXT NOT NULL DEFAULT '',
    balance_current NUMERIC(14, 2),
    balance_available NUMERIC(14, 2),
    pending_total NUMERIC(14, 2) NOT NULL DEFAULT 0,
    balance_includes_pending BOOLEAN NOT NULL DEFAULT FALSE,
    raw_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, source)
);

CREATE INDEX IF NOT EXISTS idx_fin_acct_src_snapshots_account
    ON fin.account_source_snapshots(account_id, source);

CREATE TABLE IF NOT EXISTS fin.account_source_transactions (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    source TEXT NOT NULL CHECK (source IN ('simplefin', 'plaid')),
    external_tx_id TEXT NOT NULL,
    posted_date DATE NOT NULL,
    amount NUMERIC(14, 2) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    merchant_name TEXT NOT NULL DEFAULT '',
    pending BOOLEAN NOT NULL DEFAULT FALSE,
    category TEXT NOT NULL DEFAULT '',
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    raw_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, source, external_tx_id)
);

CREATE INDEX IF NOT EXISTS idx_fin_acct_src_tx_account_source_date
    ON fin.account_source_transactions(account_id, source, posted_date DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_fin_acct_src_tx_matched
    ON fin.account_source_transactions(matched_transaction_id);

COMMENT ON TABLE fin.account_source_snapshots IS 'Per-source (SimpleFIN / Plaid) latest balance & raw payload snapshot for unified single-account Data Explorer.';
COMMENT ON TABLE fin.account_source_transactions IS 'Per-source (SimpleFIN / Plaid) raw pulled transactions with ledger deduplication match links for side-by-side Data Explorer.';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants)
ALTER TABLE fin.account_source_snapshots OWNER TO budget_owner;
ALTER TABLE fin.account_source_transactions OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.account_source_transactions CASCADE;
DROP TABLE IF EXISTS fin.account_source_snapshots CASCADE;
