-- migrate:up
-- Core financial ledger: institutions, accounts, balance history, holdings, categories, rules, transactions.

CREATE TABLE fin.institutions (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    domain TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL DEFAULT 'manual' CHECK (provider IN ('simplefin', 'manual', 'csv_ofx')),
    external_org_id TEXT UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.accounts (
    id BIGSERIAL PRIMARY KEY,
    institution_id BIGINT REFERENCES fin.institutions(id) ON DELETE SET NULL,
    external_id TEXT UNIQUE,
    code TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    account_type TEXT NOT NULL CHECK (
        account_type IN ('checking', 'savings', 'credit_card', 'investment', 'retirement', 'mortgage', 'loan', 'cash', 'other')
    ),
    currency CHAR(3) NOT NULL DEFAULT 'USD',
    current_balance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    available_balance NUMERIC(14, 2),
    credit_limit NUMERIC(14, 2),
    interest_rate NUMERIC(6, 4),
    is_asset BOOLEAN NOT NULL DEFAULT TRUE,
    include_in_net_worth BOOLEAN NOT NULL DEFAULT TRUE,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    last_synced_at TIMESTAMPTZ,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_accounts_type ON fin.accounts(account_type);

CREATE TABLE fin.account_balance_snapshots (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    snapshot_date DATE NOT NULL,
    balance NUMERIC(14, 2) NOT NULL,
    available_balance NUMERIC(14, 2),
    source TEXT NOT NULL DEFAULT 'sync',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, snapshot_date)
);
CREATE INDEX idx_fin_balance_snap_date ON fin.account_balance_snapshots(snapshot_date DESC);

CREATE TABLE fin.holdings (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    external_id TEXT,
    symbol TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    shares NUMERIC(18, 6) NOT NULL DEFAULT 0,
    cost_basis NUMERIC(14, 2),
    market_value NUMERIC(14, 2) NOT NULL DEFAULT 0,
    as_of_date DATE NOT NULL DEFAULT CURRENT_DATE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, symbol)
);

CREATE TABLE fin.categories (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    group_name TEXT NOT NULL DEFAULT 'Living',
    kind TEXT NOT NULL DEFAULT 'expense' CHECK (kind IN ('income', 'expense', 'transfer', 'savings', 'debt')),
    monthly_target NUMERIC(14, 2) NOT NULL DEFAULT 0,
    rollover_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    rollover_balance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    color TEXT NOT NULL DEFAULT '#38bdf8',
    sort_order INT NOT NULL DEFAULT 100,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Seed sensible starter categories matching household budgeting
INSERT INTO fin.categories (name, group_name, kind, monthly_target, rollover_enabled, color, sort_order) VALUES
    ('Paycheck / Salary', 'Income', 'income', 0, FALSE, '#22c55e', 1),
    ('Bonus / Other Income', 'Income', 'income', 0, FALSE, '#16a34a', 2),
    ('Mortgage & Housing', 'Fixed Housing', 'expense', 0, FALSE, '#6366f1', 10),
    ('Utilities (Electric/Gas/Water/Trash)', 'Fixed Housing', 'expense', 0, FALSE, '#818cf8', 11),
    ('Internet & Mobile', 'Fixed Housing', 'expense', 0, FALSE, '#3b82f6', 12),
    ('Food & Groceries', 'Daily Living', 'expense', 0, FALSE, '#f59e0b', 20),
    ('Dining & Going Out', 'Daily Living', 'expense', 0, FALSE, '#f97316', 21),
    ('Vehicle Fuel & Gas', 'Transportation', 'expense', 0, FALSE, '#eab308', 22),
    ('Auto Payment & Maintenance', 'Transportation', 'expense', 0, TRUE, '#d97706', 23),
    ('Childcare & Family', 'Family', 'expense', 0, FALSE, '#ec4899', 30),
    ('Health, Fitness & Insurance', 'Health & Protection', 'expense', 0, FALSE, '#14b8a6', 31),
    ('Subscriptions & Streaming', 'Recurring Services', 'expense', 0, FALSE, '#a855f7', 32),
    ('Student Loans & Debt', 'Debt', 'debt', 0, FALSE, '#ef4444', 40),
    ('Annual Sinking Funds', 'Sinking Funds', 'savings', 0, TRUE, '#06b6d4', 50),
    ('529 & Investing', 'Wealth Building', 'savings', 0, FALSE, '#10b981', 51),
    ('Shopping & Household', 'Discretionary', 'expense', 0, FALSE, '#8b5cf6', 60),
    ('Travel & Recreation', 'Discretionary', 'expense', 0, TRUE, '#0ea5e9', 61),
    ('Credit Card Payment / Transfer', 'Transfers', 'transfer', 0, FALSE, '#64748b', 90),
    ('Uncategorized', 'Other', 'expense', 0, FALSE, '#94a3b8', 99)
ON CONFLICT (name) DO NOTHING;

CREATE TABLE fin.categorization_rules (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    match_pattern TEXT NOT NULL,
    match_field TEXT NOT NULL DEFAULT 'merchant' CHECK (match_field IN ('merchant', 'description', 'any')),
    category_id BIGINT NOT NULL REFERENCES fin.categories(id) ON DELETE CASCADE,
    set_merchant_name TEXT,
    mark_transfer BOOLEAN NOT NULL DEFAULT FALSE,
    priority INT NOT NULL DEFAULT 100,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.transactions (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    external_id TEXT,
    posted_date DATE NOT NULL,
    transacted_date DATE,
    amount NUMERIC(14, 2) NOT NULL,
    merchant_name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    is_pending BOOLEAN NOT NULL DEFAULT FALSE,
    is_transfer BOOLEAN NOT NULL DEFAULT FALSE,
    transfer_pair_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    notes TEXT NOT NULL DEFAULT '',
    tags TEXT[] NOT NULL DEFAULT '{}',
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('simplefin', 'csv', 'ofx', 'manual', 'receipt')),
    raw_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, external_id)
);
CREATE INDEX idx_fin_tx_date ON fin.transactions(posted_date DESC);
CREATE INDEX idx_fin_tx_account_date ON fin.transactions(account_id, posted_date DESC);
CREATE INDEX idx_fin_tx_category ON fin.transactions(category_id);
CREATE INDEX idx_fin_tx_merchant_trgm ON fin.transactions USING gin (merchant_name gin_trgm_ops);

CREATE TABLE fin.transaction_splits (
    id BIGSERIAL PRIMARY KEY,
    transaction_id BIGINT NOT NULL REFERENCES fin.transactions(id) ON DELETE CASCADE,
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    amount NUMERIC(14, 2) NOT NULL,
    memo TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_fin_tx_splits_tx ON fin.transaction_splits(transaction_id);

ALTER TABLE fin.institutions OWNER TO budget_owner;
ALTER TABLE fin.accounts OWNER TO budget_owner;
ALTER TABLE fin.account_balance_snapshots OWNER TO budget_owner;
ALTER TABLE fin.holdings OWNER TO budget_owner;
ALTER TABLE fin.categories OWNER TO budget_owner;
ALTER TABLE fin.categorization_rules OWNER TO budget_owner;
ALTER TABLE fin.transactions OWNER TO budget_owner;
ALTER TABLE fin.transaction_splits OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.transaction_splits, fin.transactions, fin.categorization_rules,
    fin.categories, fin.holdings, fin.account_balance_snapshots, fin.accounts, fin.institutions CASCADE;
