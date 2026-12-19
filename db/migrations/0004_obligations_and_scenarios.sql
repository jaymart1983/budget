-- migrate:up
-- Recurring monthly bills, annual sinking funds, telecom/utility statements, incomes, scenarios & autopay directory.

CREATE TABLE fin.recurring_bills (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL,
    cadence TEXT NOT NULL DEFAULT 'monthly' CHECK (cadence IN ('monthly', 'annual', 'quarterly', 'semi_annual', 'weekly')),
    expected_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    due_day SMALLINT CHECK (due_day BETWEEN 1 AND 31),
    renewal_date DATE,
    account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL,
    account_label TEXT NOT NULL DEFAULT '',
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    match_pattern TEXT NOT NULL DEFAULT '',
    is_variable BOOLEAN NOT NULL DEFAULT FALSE,
    is_autopay BOOLEAN NOT NULL DEFAULT TRUE,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    sort_order INT NOT NULL DEFAULT 100,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_recurring_cadence ON fin.recurring_bills(cadence, is_active);

CREATE TABLE fin.recurring_bill_occurrences (
    id BIGSERIAL PRIMARY KEY,
    recurring_bill_id BIGINT NOT NULL REFERENCES fin.recurring_bills(id) ON DELETE CASCADE,
    budget_month DATE NOT NULL, -- Always first day of month, e.g. 2026-12-01
    expected_amount NUMERIC(14, 2) NOT NULL,
    actual_amount NUMERIC(14, 2),
    is_paid BOOLEAN NOT NULL DEFAULT FALSE,
    paid_date DATE,
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    notes TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (recurring_bill_id, budget_month)
);
CREATE INDEX idx_fin_bill_occ_month ON fin.recurring_bill_occurrences(budget_month);

CREATE TABLE fin.bill_statements (
    id BIGSERIAL PRIMARY KEY,
    recurring_bill_id BIGINT REFERENCES fin.recurring_bills(id) ON DELETE SET NULL,
    provider_name TEXT NOT NULL,
    statement_date DATE NOT NULL,
    due_date DATE,
    total_amount NUMERIC(14, 2) NOT NULL,
    previous_amount NUMERIC(14, 2),
    source TEXT NOT NULL DEFAULT 'gemini_mcp' CHECK (source IN ('gemini_mcp', 'gemini_api', 'manual', 'email')),
    source_ref TEXT UNIQUE,
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    summary TEXT NOT NULL DEFAULT '',
    raw_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_bill_stmt_provider_date ON fin.bill_statements(provider_name, statement_date DESC);

CREATE TABLE fin.bill_statement_lines (
    id BIGSERIAL PRIMARY KEY,
    bill_statement_id BIGINT NOT NULL REFERENCES fin.bill_statements(id) ON DELETE CASCADE,
    line_label TEXT NOT NULL,
    line_type TEXT NOT NULL DEFAULT 'charge' CHECK (line_type IN ('plan', 'device', 'tax_fee', 'discount', 'usage', 'charge')),
    amount NUMERIC(14, 2) NOT NULL,
    notes TEXT NOT NULL DEFAULT ''
);

CREATE TABLE fin.income_sources (
    id BIGSERIAL PRIMARY KEY,
    earner_name TEXT NOT NULL,
    source_name TEXT NOT NULL,
    pay_cadence TEXT NOT NULL DEFAULT 'semi_monthly' CHECK (pay_cadence IN ('weekly', 'biweekly', 'semi_monthly', 'monthly', 'annual_bonus')),
    net_per_paycheck NUMERIC(14, 2) NOT NULL DEFAULT 0,
    gross_annual NUMERIC(14, 2),
    annual_bonus NUMERIC(14, 2) NOT NULL DEFAULT 0,
    retirement_contrib_per_paycheck NUMERIC(14, 2) NOT NULL DEFAULT 0,
    employer_match_per_paycheck NUMERIC(14, 2) NOT NULL DEFAULT 0,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.budget_scenarios (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    is_baseline BOOLEAN NOT NULL DEFAULT FALSE,
    monthly_net_income NUMERIC(14, 2) NOT NULL DEFAULT 0,
    annual_bonuses NUMERIC(14, 2) NOT NULL DEFAULT 0,
    personal_draws_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0,
    retirement_current_balance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    retirement_monthly_contrib NUMERIC(14, 2) NOT NULL DEFAULT 0,
    retirement_years INT NOT NULL DEFAULT 20,
    retirement_return_rate NUMERIC(6, 4) NOT NULL DEFAULT 0.08,
    safe_withdrawal_rate NUMERIC(6, 4) NOT NULL DEFAULT 0.04,
    gas_miles_per_month NUMERIC(10, 2) NOT NULL DEFAULT 1000,
    gas_mpg NUMERIC(8, 2) NOT NULL DEFAULT 20,
    gas_price_per_gallon NUMERIC(8, 3) NOT NULL DEFAULT 3.75,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.scenario_items (
    id BIGSERIAL PRIMARY KEY,
    scenario_id BIGINT NOT NULL REFERENCES fin.budget_scenarios(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    cadence TEXT NOT NULL DEFAULT 'monthly' CHECK (cadence IN ('monthly', 'annual')),
    amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    account_label TEXT NOT NULL DEFAULT '',
    category_name TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_fin_scenario_items_scenario ON fin.scenario_items(scenario_id);

CREATE TABLE fin.autopay_directory (
    id BIGSERIAL PRIMARY KEY,
    merchant_name TEXT NOT NULL UNIQUE,
    account_label TEXT NOT NULL DEFAULT '',
    account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL,
    billing_address_note TEXT NOT NULL DEFAULT '',
    portal_url TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE fin.recurring_bills OWNER TO budget_owner;
ALTER TABLE fin.recurring_bill_occurrences OWNER TO budget_owner;
ALTER TABLE fin.bill_statements OWNER TO budget_owner;
ALTER TABLE fin.bill_statement_lines OWNER TO budget_owner;
ALTER TABLE fin.income_sources OWNER TO budget_owner;
ALTER TABLE fin.budget_scenarios OWNER TO budget_owner;
ALTER TABLE fin.scenario_items OWNER TO budget_owner;
ALTER TABLE fin.autopay_directory OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.autopay_directory, fin.scenario_items, fin.budget_scenarios,
    fin.income_sources, fin.bill_statement_lines, fin.bill_statements,
    fin.recurring_bill_occurrences, fin.recurring_bills CASCADE;
