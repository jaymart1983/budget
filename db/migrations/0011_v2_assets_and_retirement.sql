-- migrate:up
-- V2 Physical Asset Valuations (Real Estate, Vehicles, RVs via monthly Gemini grounding) and Retirement & Goal History.

CREATE TABLE fin.asset_profiles (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL UNIQUE REFERENCES fin.accounts(id) ON DELETE CASCADE,
    asset_class TEXT NOT NULL DEFAULT 'other' CHECK (asset_class IN ('real_estate', 'vehicle', 'rv_trailer', 'other')),
    address TEXT NOT NULL DEFAULT '',
    zip_code TEXT NOT NULL DEFAULT '',
    bedrooms SMALLINT,
    bathrooms NUMERIC(4, 1),
    sqft INT,
    vin TEXT NOT NULL DEFAULT '',
    year SMALLINT,
    make TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    trim TEXT NOT NULL DEFAULT '',
    mileage INT,
    condition TEXT NOT NULL DEFAULT 'good',
    auto_valuate BOOLEAN NOT NULL DEFAULT TRUE,
    last_valuated_at TIMESTAMPTZ,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.asset_valuations (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    valuation_date DATE NOT NULL DEFAULT CURRENT_DATE,
    estimated_value NUMERIC(14, 2) NOT NULL,
    low_value NUMERIC(14, 2),
    high_value NUMERIC(14, 2),
    source TEXT NOT NULL DEFAULT 'gemini_search' CHECK (source IN ('gemini_search', 'manual', 'nhtsa_vin')),
    status TEXT NOT NULL DEFAULT 'applied' CHECK (status IN ('applied', 'needs_review', 'rejected')),
    summary TEXT NOT NULL DEFAULT '',
    citations JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_asset_valuations_acc ON fin.asset_valuations(account_id, valuation_date DESC);

CREATE TABLE fin.retirement_plans (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL DEFAULT 'Primary Household Plan',
    target_retirement_date DATE NOT NULL DEFAULT '2044-06-01',
    current_age INT NOT NULL DEFAULT 42,
    spouse_age INT NOT NULL DEFAULT 40,
    monthly_contribution_override NUMERIC(14, 2),
    expected_annual_return NUMERIC(6, 4) NOT NULL DEFAULT 0.0750,
    inflation_rate NUMERIC(6, 4) NOT NULL DEFAULT 0.0280,
    safe_withdrawal_rate NUMERIC(6, 4) NOT NULL DEFAULT 0.0400,
    target_monthly_income_today NUMERIC(14, 2) NOT NULL DEFAULT 8500.00,
    ss_earner1_monthly NUMERIC(14, 2) NOT NULL DEFAULT 2600.00,
    ss_earner1_claim_age INT NOT NULL DEFAULT 67,
    ss_earner2_monthly NUMERIC(14, 2) NOT NULL DEFAULT 2100.00,
    ss_earner2_claim_age INT NOT NULL DEFAULT 67,
    real_estate_investments JSONB NOT NULL DEFAULT '[]'::jsonb,
    goal_statement TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.retirement_goal_history (
    id BIGSERIAL PRIMARY KEY,
    retirement_plan_id BIGINT NOT NULL REFERENCES fin.retirement_plans(id) ON DELETE CASCADE,
    goal_statement TEXT NOT NULL,
    target_retirement_date DATE,
    target_monthly_income_today NUMERIC(14, 2),
    ai_alignment_score INT,
    ai_review_summary TEXT NOT NULL DEFAULT '',
    ai_recommendations JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_retirement_goal_hist ON fin.retirement_goal_history(retirement_plan_id, created_at DESC);

ALTER TABLE fin.asset_profiles OWNER TO budget_owner;
ALTER TABLE fin.asset_valuations OWNER TO budget_owner;
ALTER TABLE fin.retirement_plans OWNER TO budget_owner;
ALTER TABLE fin.retirement_goal_history OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.retirement_goal_history, fin.retirement_plans,
    fin.asset_valuations, fin.asset_profiles CASCADE;
