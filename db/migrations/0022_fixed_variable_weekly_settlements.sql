-- migrate:up
-- Replace 'progressive' item_kind with clean Fixed vs. Variable amount_type,
-- add Biweekly/Weekly + Nth-Weekday scheduling, auto-matching amount range & day tolerance,
-- 5-week / 5-weekend scaling, and persisting prior-month surplus settlements.

-- 1. Zero-loss migration of any existing 'progressive' rows -> 'variable_bucket'
UPDATE fin.recurring_bills
SET item_kind = 'variable_bucket',
    is_variable = TRUE,
    group_all_matches = TRUE,
    updated_at = NOW()
WHERE item_kind = 'progressive';

UPDATE fin.monthly_budget_lines
SET item_kind = 'variable_bucket',
    updated_at = NOW()
WHERE item_kind = 'progressive';

UPDATE fin.alternate_budget_items
SET item_kind = 'variable_bucket',
    updated_at = NOW()
WHERE item_kind = 'progressive';

-- Tighten item_kind CHECK constraints (remove 'progressive')
ALTER TABLE fin.recurring_bills
    DROP CONSTRAINT IF EXISTS recurring_bills_item_kind_check;
ALTER TABLE fin.recurring_bills
    ADD CONSTRAINT recurring_bills_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));

ALTER TABLE fin.monthly_budget_lines
    DROP CONSTRAINT IF EXISTS monthly_budget_lines_item_kind_check;
ALTER TABLE fin.monthly_budget_lines
    ADD CONSTRAINT monthly_budget_lines_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));

ALTER TABLE fin.alternate_budget_items
    DROP CONSTRAINT IF EXISTS alternate_budget_items_item_kind_check;
ALTER TABLE fin.alternate_budget_items
    ADD CONSTRAINT alternate_budget_items_item_kind_check
    CHECK (item_kind IN ('bill', 'variable_bucket', 'sinking_fund'));

-- 2. Expand cadence CHECK constraints to include 'biweekly'
ALTER TABLE fin.recurring_bills
    DROP CONSTRAINT IF EXISTS recurring_bills_cadence_check;
ALTER TABLE fin.recurring_bills
    ADD CONSTRAINT recurring_bills_cadence_check
    CHECK (cadence IN ('monthly', 'biweekly', 'weekly', 'quarterly', 'semi_annual', 'annual'));

ALTER TABLE fin.alternate_budget_items
    DROP CONSTRAINT IF EXISTS alternate_budget_items_cadence_check;
ALTER TABLE fin.alternate_budget_items
    ADD CONSTRAINT alternate_budget_items_cadence_check
    CHECK (cadence IN ('monthly', 'biweekly', 'weekly', 'quarterly', 'semi_annual', 'annual'));

-- 3. Add Fixed/Variable amount_type, schedule rules, auto-match bounds, and 5-weekend scaling
ALTER TABLE fin.recurring_bills
    ADD COLUMN IF NOT EXISTS amount_type TEXT NOT NULL DEFAULT 'fixed'
        CHECK (amount_type IN ('fixed', 'variable')),
    ADD COLUMN IF NOT EXISTS schedule_mode TEXT NOT NULL DEFAULT 'day_of_month'
        CHECK (schedule_mode IN ('day_of_month', 'weekdays', 'nth_weekday')),
    ADD COLUMN IF NOT EXISTS schedule_weekdays SMALLINT[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS schedule_nth SMALLINT
        CHECK (schedule_nth IS NULL OR schedule_nth IN (-1, 1, 2, 3, 4, 5)),
    ADD COLUMN IF NOT EXISTS per_occurrence_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_min_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_max_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_day_tolerance INT NOT NULL DEFAULT 3
        CHECK (match_day_tolerance >= 0 AND match_day_tolerance <= 14),
    ADD COLUMN IF NOT EXISTS scale_five_weekends BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE fin.recurring_bills
SET amount_type = 'variable'
WHERE is_variable = TRUE OR item_kind = 'variable_bucket';

ALTER TABLE fin.monthly_budget_lines
    ADD COLUMN IF NOT EXISTS cadence TEXT NOT NULL DEFAULT 'monthly'
        CHECK (cadence IN ('monthly', 'biweekly', 'weekly', 'quarterly', 'semi_annual', 'annual')),
    ADD COLUMN IF NOT EXISTS amount_type TEXT NOT NULL DEFAULT 'fixed'
        CHECK (amount_type IN ('fixed', 'variable')),
    ADD COLUMN IF NOT EXISTS schedule_mode TEXT NOT NULL DEFAULT 'day_of_month'
        CHECK (schedule_mode IN ('day_of_month', 'weekdays', 'nth_weekday')),
    ADD COLUMN IF NOT EXISTS schedule_weekdays SMALLINT[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS schedule_nth SMALLINT
        CHECK (schedule_nth IS NULL OR schedule_nth IN (-1, 1, 2, 3, 4, 5)),
    ADD COLUMN IF NOT EXISTS per_occurrence_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_pattern TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS match_min_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_max_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_day_tolerance INT NOT NULL DEFAULT 3
        CHECK (match_day_tolerance >= 0 AND match_day_tolerance <= 14),
    ADD COLUMN IF NOT EXISTS scale_five_weekends BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS scale_note TEXT NOT NULL DEFAULT '';

UPDATE fin.monthly_budget_lines
SET amount_type = 'variable'
WHERE item_kind = 'variable_bucket';

ALTER TABLE fin.alternate_budget_items
    ADD COLUMN IF NOT EXISTS amount_type TEXT NOT NULL DEFAULT 'fixed'
        CHECK (amount_type IN ('fixed', 'variable')),
    ADD COLUMN IF NOT EXISTS schedule_mode TEXT NOT NULL DEFAULT 'day_of_month'
        CHECK (schedule_mode IN ('day_of_month', 'weekdays', 'nth_weekday')),
    ADD COLUMN IF NOT EXISTS schedule_weekdays SMALLINT[] NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS schedule_nth SMALLINT
        CHECK (schedule_nth IS NULL OR schedule_nth IN (-1, 1, 2, 3, 4, 5)),
    ADD COLUMN IF NOT EXISTS per_occurrence_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_pattern TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS match_min_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_max_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS match_day_tolerance INT NOT NULL DEFAULT 3
        CHECK (match_day_tolerance >= 0 AND match_day_tolerance <= 14),
    ADD COLUMN IF NOT EXISTS scale_five_weekends BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE fin.alternate_budget_items
SET amount_type = 'variable'
WHERE item_kind = 'variable_bucket';

COMMENT ON COLUMN fin.recurring_bills.amount_type IS 'Clean Fixed vs Variable budget amount classification.';
COMMENT ON COLUMN fin.recurring_bills.schedule_mode IS 'Schedule pattern: day_of_month (1-31), weekdays (Sun-Sat for weekly/biweekly), or nth_weekday (e.g. 1st Mon).';
COMMENT ON COLUMN fin.recurring_bills.schedule_weekdays IS 'Zero-indexed weekdays (0=Sun..6=Sat) for weekly/biweekly or nth_weekday schedules.';
COMMENT ON COLUMN fin.recurring_bills.schedule_nth IS 'Nth occurrence in month (1..5 or -1 for Last) when schedule_mode = nth_weekday.';
COMMENT ON COLUMN fin.recurring_bills.per_occurrence_amount IS 'Base expected/average dollar amount per single occurrence (scaled by occurrence count for weekly/biweekly).';
COMMENT ON COLUMN fin.recurring_bills.match_min_amount IS 'Optional minimum absolute dollar amount for ledger auto-matching.';
COMMENT ON COLUMN fin.recurring_bills.match_max_amount IS 'Optional maximum absolute dollar amount for ledger auto-matching.';
COMMENT ON COLUMN fin.recurring_bills.match_day_tolerance IS 'Allowed +/- day window around scheduled date(s) for ledger auto-matching.';
COMMENT ON COLUMN fin.recurring_bills.scale_five_weekends IS 'When true on monthly variable items, scales expected amount by 5/4 in 5-weekend calendar months.';

-- 4. Persisting Month-End Surplus Settlement table (locked closing-month snapshot across rollover)
CREATE TABLE IF NOT EXISTS fin.surplus_settlements (
    id BIGSERIAL PRIMARY KEY,
    budget_month DATE NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'settled', 'dismissed')),
    checking_balance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    remaining_this_month NUMERIC(14, 2) NOT NULL DEFAULT 0,
    expected_first_paychecks NUMERIC(14, 2) NOT NULL DEFAULT 0,
    next_month_budget_total NUMERIC(14, 2) NOT NULL DEFAULT 0,
    raw_surplus NUMERIC(14, 2) NOT NULL DEFAULT 0,
    cc_balance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    cc_budget_total NUMERIC(14, 2) NOT NULL DEFAULT 0,
    cc_surplus_split_pct NUMERIC(5, 2) NOT NULL DEFAULT 100.00,
    est_cc_payment NUMERIC(14, 2) NOT NULL DEFAULT 0,
    snowball_surplus NUMERIC(14, 2) NOT NULL DEFAULT 0,
    snapshot_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    locked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    settled_at TIMESTAMPTZ,
    settled_by TEXT NOT NULL DEFAULT '',
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    debit_threshold NUMERIC(14, 2) NOT NULL DEFAULT 1000.00,
    notes TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_surplus_settlements_status ON fin.surplus_settlements(status, budget_month DESC);

COMMENT ON TABLE fin.surplus_settlements IS 'Locked month-end surplus & credit card payment settlement snapshots that persist across month rollover until cleared by a primary checking debit or manual confirmation.';
COMMENT ON COLUMN fin.surplus_settlements.debit_threshold IS 'Minimum primary Checking outflow dollar amount after month-end that auto-clears a pending prior-month settlement.';

-- 5. Least-privilege 5-role grants on fin schema (zero auth grants to readonly/explorer)
ALTER TABLE fin.surplus_settlements OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.surplus_settlements CASCADE;

ALTER TABLE fin.alternate_budget_items
    DROP COLUMN IF EXISTS scale_five_weekends,
    DROP COLUMN IF EXISTS match_day_tolerance,
    DROP COLUMN IF EXISTS match_max_amount,
    DROP COLUMN IF EXISTS match_min_amount,
    DROP COLUMN IF EXISTS match_pattern,
    DROP COLUMN IF EXISTS per_occurrence_amount,
    DROP COLUMN IF EXISTS schedule_nth,
    DROP COLUMN IF EXISTS schedule_weekdays,
    DROP COLUMN IF EXISTS schedule_mode,
    DROP COLUMN IF EXISTS amount_type;

ALTER TABLE fin.monthly_budget_lines
    DROP COLUMN IF EXISTS scale_note,
    DROP COLUMN IF EXISTS scale_five_weekends,
    DROP COLUMN IF EXISTS match_day_tolerance,
    DROP COLUMN IF EXISTS match_max_amount,
    DROP COLUMN IF EXISTS match_min_amount,
    DROP COLUMN IF EXISTS match_pattern,
    DROP COLUMN IF EXISTS per_occurrence_amount,
    DROP COLUMN IF EXISTS schedule_nth,
    DROP COLUMN IF EXISTS schedule_weekdays,
    DROP COLUMN IF EXISTS schedule_mode,
    DROP COLUMN IF EXISTS amount_type,
    DROP COLUMN IF EXISTS cadence;

ALTER TABLE fin.recurring_bills
    DROP COLUMN IF EXISTS scale_five_weekends,
    DROP COLUMN IF EXISTS match_day_tolerance,
    DROP COLUMN IF EXISTS match_max_amount,
    DROP COLUMN IF EXISTS match_min_amount,
    DROP COLUMN IF EXISTS per_occurrence_amount,
    DROP COLUMN IF EXISTS schedule_nth,
    DROP COLUMN IF EXISTS schedule_weekdays,
    DROP COLUMN IF EXISTS schedule_mode,
    DROP COLUMN IF EXISTS amount_type;
