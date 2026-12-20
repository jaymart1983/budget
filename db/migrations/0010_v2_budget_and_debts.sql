-- migrate:up
-- V2 Core Budget (This Month sheets, Main Budget link health & price drift, Named Alternate Budgets) and Auto-Amortizing Debts.

ALTER TABLE fin.recurring_bills
    ADD COLUMN IF NOT EXISTS item_kind TEXT NOT NULL DEFAULT 'bill'
        CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund')),
    ADD COLUMN IF NOT EXISTS cut_flexibility TEXT NOT NULL DEFAULT 'essential'
        CHECK (cut_flexibility IN ('essential', 'sticky', 'easy_to_cut')),
    ADD COLUMN IF NOT EXISTS previous_expected_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS price_review_status TEXT NOT NULL DEFAULT 'ok'
        CHECK (price_review_status IN ('ok', 'needs_review')),
    ADD COLUMN IF NOT EXISTS price_changed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS last_seen_tx_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS last_seen_at TIMESTAMPTZ;

CREATE TABLE fin.monthly_budgets (
    id BIGSERIAL PRIMARY KEY,
    budget_month DATE NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('draft', 'active', 'closed')),
    checking_balance_override NUMERIC(14, 2),
    expected_first_paychecks NUMERIC(14, 2),
    projected_surplus NUMERIC(14, 2),
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_monthly_budgets_month ON fin.monthly_budgets(budget_month DESC);

CREATE TABLE fin.monthly_budget_lines (
    id BIGSERIAL PRIMARY KEY,
    monthly_budget_id BIGINT NOT NULL REFERENCES fin.monthly_budgets(id) ON DELETE CASCADE,
    recurring_bill_id BIGINT REFERENCES fin.recurring_bills(id) ON DELETE SET NULL,
    name TEXT NOT NULL,
    item_kind TEXT NOT NULL DEFAULT 'bill' CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund')),
    cut_flexibility TEXT NOT NULL DEFAULT 'essential' CHECK (cut_flexibility IN ('essential', 'sticky', 'easy_to_cut')),
    expected_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    actual_amount NUMERIC(14, 2),
    is_paid BOOLEAN NOT NULL DEFAULT FALSE,
    paid_date DATE,
    due_day SMALLINT CHECK (due_day BETWEEN 1 AND 31),
    account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL,
    account_label TEXT NOT NULL DEFAULT '',
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    price_changed BOOLEAN NOT NULL DEFAULT FALSE,
    previous_amount NUMERIC(14, 2),
    sort_order INT NOT NULL DEFAULT 100,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_monthly_lines_budget ON fin.monthly_budget_lines(monthly_budget_id, sort_order);

CREATE TABLE fin.alternate_budgets (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    source_month DATE,
    monthly_net_income NUMERIC(14, 2) NOT NULL DEFAULT 0,
    annual_bonuses NUMERIC(14, 2) NOT NULL DEFAULT 0,
    is_archived BOOLEAN NOT NULL DEFAULT FALSE,
    promoted_at TIMESTAMPTZ,
    sort_order INT NOT NULL DEFAULT 100,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.alternate_budget_items (
    id BIGSERIAL PRIMARY KEY,
    alternate_budget_id BIGINT NOT NULL REFERENCES fin.alternate_budgets(id) ON DELETE CASCADE,
    source_recurring_bill_id BIGINT REFERENCES fin.recurring_bills(id) ON DELETE SET NULL,
    name TEXT NOT NULL,
    item_kind TEXT NOT NULL DEFAULT 'bill' CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund')),
    cadence TEXT NOT NULL DEFAULT 'monthly' CHECK (cadence IN ('monthly', 'annual', 'quarterly', 'semi_annual', 'weekly')),
    cut_flexibility TEXT NOT NULL DEFAULT 'essential' CHECK (cut_flexibility IN ('essential', 'sticky', 'easy_to_cut')),
    expected_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    account_label TEXT NOT NULL DEFAULT '',
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    due_day SMALLINT CHECK (due_day BETWEEN 1 AND 31),
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    sort_order INT NOT NULL DEFAULT 100,
    notes TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_fin_alt_budget_items_alt ON fin.alternate_budget_items(alternate_budget_id, sort_order);

CREATE TABLE fin.debt_profiles (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL UNIQUE REFERENCES fin.accounts(id) ON DELETE CASCADE,
    apr NUMERIC(7, 4) NOT NULL DEFAULT 0,
    scheduled_payment NUMERIC(14, 2) NOT NULL DEFAULT 0,
    payoff_date DATE,
    payment_match_pattern TEXT NOT NULL DEFAULT '',
    auto_amortize BOOLEAN NOT NULL DEFAULT FALSE,
    last_amortized_tx_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    last_amortized_date DATE,
    last_reconciled_at TIMESTAMPTZ,
    tax_interest_category TEXT NOT NULL DEFAULT 'none'
        CHECK (tax_interest_category IN ('none', 'mortgage_1098', 'student_loan_1098e', 'heloc')),
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.debt_reconciliations (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    reconcile_date DATE NOT NULL DEFAULT CURRENT_DATE,
    kind TEXT NOT NULL DEFAULT 'manual_reconcile' CHECK (kind IN ('auto_payment', 'manual_reconcile')),
    previous_balance NUMERIC(14, 2) NOT NULL,
    new_balance NUMERIC(14, 2) NOT NULL,
    payment_amount NUMERIC(14, 2),
    principal_paid NUMERIC(14, 2),
    interest_paid NUMERIC(14, 2),
    transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_debt_reconciliations_acc ON fin.debt_reconciliations(account_id, reconcile_date DESC);

ALTER TABLE fin.monthly_budgets OWNER TO budget_owner;
ALTER TABLE fin.monthly_budget_lines OWNER TO budget_owner;
ALTER TABLE fin.alternate_budgets OWNER TO budget_owner;
ALTER TABLE fin.alternate_budget_items OWNER TO budget_owner;
ALTER TABLE fin.debt_profiles OWNER TO budget_owner;
ALTER TABLE fin.debt_reconciliations OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.debt_reconciliations, fin.debt_profiles,
    fin.alternate_budget_items, fin.alternate_budgets,
    fin.monthly_budget_lines, fin.monthly_budgets CASCADE;

ALTER TABLE fin.recurring_bills
    DROP COLUMN IF EXISTS last_seen_at,
    DROP COLUMN IF EXISTS last_seen_tx_id,
    DROP COLUMN IF EXISTS price_changed_at,
    DROP COLUMN IF EXISTS price_review_status,
    DROP COLUMN IF EXISTS previous_expected_amount,
    DROP COLUMN IF EXISTS cut_flexibility,
    DROP COLUMN IF EXISTS item_kind;
