-- migrate:up
-- Change default Credit Card surplus allocation split from 50% to 100%
-- so all positive EOM surplus + CC-funded budget items apply toward paying down
-- credit card balances first (capped at total CC balance) unless adjusted via slider.

ALTER TABLE fin.monthly_budgets
    ALTER COLUMN cc_surplus_split_pct SET DEFAULT 100.00;

UPDATE fin.monthly_budgets
SET cc_surplus_split_pct = 100.00,
    updated_at = NOW()
WHERE cc_surplus_split_pct = 50.00;

COMMENT ON COLUMN fin.monthly_budgets.cc_surplus_split_pct IS 'Percentage (0-100, default 100) of positive Checking surplus allocated toward extra Credit Card prepayment when total CC balance exceeds capacity; remainder flows to Debt Snowball surplus.';

-- Least-privilege 5-role grants on fin schema (zero auth grants to readonly/explorer)
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
ALTER TABLE fin.monthly_budgets
    ALTER COLUMN cc_surplus_split_pct SET DEFAULT 50.00;

COMMENT ON COLUMN fin.monthly_budgets.cc_surplus_split_pct IS 'Percentage (0-100, default 50) of positive Checking surplus allocated toward extra Credit Card prepayment when total CC balance exceeds capacity; remainder flows to Debt Snowball surplus.';
