-- migrate:up
-- V2 Test-Drive Refinements: multi-transaction bill linking, Employer Reimbursement category/flag,
-- dynamic quarterly/percentage bonus modeling on Person @ Company income sources, and local tax tracking.

ALTER TABLE fin.recurring_bills
    ADD COLUMN IF NOT EXISTS group_all_matches BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE fin.monthly_line_transactions (
    id BIGSERIAL PRIMARY KEY,
    monthly_budget_line_id BIGINT NOT NULL REFERENCES fin.monthly_budget_lines(id) ON DELETE CASCADE,
    transaction_id BIGINT NOT NULL REFERENCES fin.transactions(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (monthly_budget_line_id, transaction_id)
);
CREATE INDEX idx_fin_mlt_line ON fin.monthly_line_transactions(monthly_budget_line_id);
CREATE INDEX idx_fin_mlt_tx ON fin.monthly_line_transactions(transaction_id);

-- Expand categories.kind to support 'reimbursement' and add transactions.is_reimbursement
ALTER TABLE fin.categories DROP CONSTRAINT IF EXISTS categories_kind_check;
ALTER TABLE fin.categories ADD CONSTRAINT categories_kind_check CHECK (
    kind IN ('income', 'expense', 'transfer', 'savings', 'debt', 'reimbursement')
);

ALTER TABLE fin.transactions
    ADD COLUMN IF NOT EXISTS is_reimbursement BOOLEAN NOT NULL DEFAULT FALSE;

INSERT INTO fin.categories (name, group_name, kind, monthly_target, color, sort_order)
VALUES ('Employer Reimbursement', 'Reimbursements', 'reimbursement', 0, '#38bdf8', 95)
ON CONFLICT (name) DO NOTHING;

-- Dynamic quarterly / percent-of-salary performance bonus modeling on unified Person @ Company income sources
ALTER TABLE fin.income_sources DROP CONSTRAINT IF EXISTS income_sources_pay_cadence_check;
ALTER TABLE fin.income_sources ADD CONSTRAINT income_sources_pay_cadence_check CHECK (
    pay_cadence IN ('weekly', 'biweekly', 'semi_monthly', 'monthly', 'quarterly', 'annual', 'annual_bonus')
);

ALTER TABLE fin.income_sources
    ADD COLUMN IF NOT EXISTS bonus_cadence TEXT NOT NULL DEFAULT 'none'
        CHECK (bonus_cadence IN ('none', 'quarterly', 'semi_annual', 'annual')),
    ADD COLUMN IF NOT EXISTS bonus_mode TEXT NOT NULL DEFAULT 'fixed'
        CHECK (bonus_mode IN ('fixed', 'percent_of_salary')),
    ADD COLUMN IF NOT EXISTS bonus_fixed_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS bonus_target_pct NUMERIC(7, 4) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS bonus_perf_multiplier NUMERIC(6, 4) NOT NULL DEFAULT 1.0000,
    ADD COLUMN IF NOT EXISTS bonus_est_tax_rate NUMERIC(6, 4) NOT NULL DEFAULT 0.3000,
    ADD COLUMN IF NOT EXISTS bonus_contrib_401k_pct NUMERIC(6, 4) NOT NULL DEFAULT 0.0000;

-- Track local tax withholding on paystubs alongside Federal, State, and FICA
ALTER TABLE fin.paystubs
    ADD COLUMN IF NOT EXISTS local_tax_withheld NUMERIC(14, 2) NOT NULL DEFAULT 0;

ALTER TABLE fin.monthly_line_transactions OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.monthly_line_transactions CASCADE;

ALTER TABLE fin.paystubs
    DROP COLUMN IF EXISTS local_tax_withheld;

ALTER TABLE fin.income_sources
    DROP COLUMN IF EXISTS bonus_contrib_401k_pct,
    DROP COLUMN IF EXISTS bonus_est_tax_rate,
    DROP COLUMN IF EXISTS bonus_perf_multiplier,
    DROP COLUMN IF EXISTS bonus_target_pct,
    DROP COLUMN IF EXISTS bonus_fixed_amount,
    DROP COLUMN IF EXISTS bonus_mode,
    DROP COLUMN IF EXISTS bonus_cadence;

ALTER TABLE fin.transactions
    DROP COLUMN IF EXISTS is_reimbursement;

ALTER TABLE fin.recurring_bills
    DROP COLUMN IF EXISTS group_all_matches;
