-- migrate:up
-- Additive schema for progressive budget lines, multi-transaction amount overrides,
-- manual paid & per-month estimated remaining overrides, funding accounts per budget item,
-- and monthly Credit Card prepayment / snowball surplus split configuration.

-- 1. Expand item_kind CHECK constraints to support 'progressive' alongside fixed bills & variable buckets
ALTER TABLE fin.recurring_bills
    DROP CONSTRAINT IF EXISTS recurring_bills_item_kind_check;
ALTER TABLE fin.recurring_bills
    ADD CONSTRAINT recurring_bills_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund', 'progressive'));

ALTER TABLE fin.monthly_budget_lines
    DROP CONSTRAINT IF EXISTS monthly_budget_lines_item_kind_check;
ALTER TABLE fin.monthly_budget_lines
    ADD CONSTRAINT monthly_budget_lines_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund', 'progressive'));

ALTER TABLE fin.alternate_budget_items
    DROP CONSTRAINT IF EXISTS alternate_budget_items_item_kind_check;
ALTER TABLE fin.alternate_budget_items
    ADD CONSTRAINT alternate_budget_items_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund', 'progressive'));

-- 2. Progressive / bucket manual paid, per-month estimated remaining override, and funding account
ALTER TABLE fin.monthly_budget_lines
    ADD COLUMN IF NOT EXISTS manual_paid_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS estimated_remaining_override NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS funding_account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL;

ALTER TABLE fin.recurring_bills
    ADD COLUMN IF NOT EXISTS funding_account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL;

ALTER TABLE fin.alternate_budget_items
    ADD COLUMN IF NOT EXISTS funding_account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_fin_mbl_funding_acct ON fin.monthly_budget_lines(funding_account_id) WHERE funding_account_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fin_rb_funding_acct ON fin.recurring_bills(funding_account_id) WHERE funding_account_id IS NOT NULL;

COMMENT ON COLUMN fin.monthly_budget_lines.manual_paid_amount IS 'Cash or pending payments recorded manually toward this budget line (total_paid = linked_paid_total + manual_paid_amount).';
COMMENT ON COLUMN fin.monthly_budget_lines.estimated_remaining_override IS 'Per-month manual override for estimated remaining spend on progressive/bucket lines (does not alter recurring template or future months).';
COMMENT ON COLUMN fin.monthly_budget_lines.funding_account_id IS 'Financial account (e.g. primary checking or credit card) funding this budget item for per-account breakdown & CC payment planning.';
COMMENT ON COLUMN fin.recurring_bills.funding_account_id IS 'Default funding financial account copied onto monthly budget lines when generating a month.';
COMMENT ON COLUMN fin.alternate_budget_items.funding_account_id IS 'Funding financial account for items in an alternate budget scenario.';

-- 3. Multi-transaction link metadata on fin.monthly_line_transactions
ALTER TABLE fin.monthly_line_transactions
    ADD COLUMN IF NOT EXISTS amount_override NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS linked_at TIMESTAMPTZ NOT NULL DEFAULT NOW();

COMMENT ON COLUMN fin.monthly_line_transactions.amount_override IS 'Optional partial/adjusted dollar amount counted from this linked transaction toward the budget line.';
COMMENT ON COLUMN fin.monthly_line_transactions.linked_at IS 'Timestamp when the transaction was linked to the monthly budget line.';

-- 4. User-configurable monthly Credit Card prepayment vs Debt Snowball surplus split (%)
ALTER TABLE fin.monthly_budgets
    ADD COLUMN IF NOT EXISTS cc_surplus_split_pct NUMERIC(5, 2) NOT NULL DEFAULT 50.00
        CHECK (cc_surplus_split_pct >= 0 AND cc_surplus_split_pct <= 100);

COMMENT ON COLUMN fin.monthly_budgets.cc_surplus_split_pct IS 'Percentage (0-100, default 50) of positive Checking surplus allocated toward extra Credit Card prepayment when total CC balance exceeds capacity; remainder flows to Debt Snowball surplus.';

-- 5. Least-privilege 5-role grants on fin schema (zero auth grants to readonly/explorer)
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
ALTER TABLE fin.monthly_budgets
    DROP COLUMN IF EXISTS cc_surplus_split_pct;

ALTER TABLE fin.monthly_line_transactions
    DROP COLUMN IF EXISTS linked_at,
    DROP COLUMN IF EXISTS amount_override;

DROP INDEX IF EXISTS fin.idx_fin_rb_funding_acct;
DROP INDEX IF EXISTS fin.idx_fin_mbl_funding_acct;

ALTER TABLE fin.alternate_budget_items
    DROP COLUMN IF EXISTS funding_account_id;

ALTER TABLE fin.recurring_bills
    DROP COLUMN IF EXISTS funding_account_id;

ALTER TABLE fin.monthly_budget_lines
    DROP COLUMN IF EXISTS funding_account_id,
    DROP COLUMN IF EXISTS estimated_remaining_override,
    DROP COLUMN IF EXISTS manual_paid_amount;

ALTER TABLE fin.alternate_budget_items
    DROP CONSTRAINT IF EXISTS alternate_budget_items_item_kind_check;
ALTER TABLE fin.alternate_budget_items
    ADD CONSTRAINT alternate_budget_items_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));

ALTER TABLE fin.monthly_budget_lines
    DROP CONSTRAINT IF EXISTS monthly_budget_lines_item_kind_check;
ALTER TABLE fin.monthly_budget_lines
    ADD CONSTRAINT monthly_budget_lines_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));

ALTER TABLE fin.recurring_bills
    DROP CONSTRAINT IF EXISTS recurring_bills_item_kind_check;
ALTER TABLE fin.recurring_bills
    ADD CONSTRAINT recurring_bills_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));
