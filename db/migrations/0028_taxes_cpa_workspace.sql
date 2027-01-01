-- migrate:up
-- Full Multi-Year / Multi-State AI CPA Taxes Command Center (/taxes):
-- Household-scoped tax years, multi-state returns, required tax document checklist
-- with AI document parsing, and year-scoped AI CPA conversation history.

CREATE TABLE IF NOT EXISTS fin.tax_years (
    id BIGSERIAL PRIMARY KEY,
    household_id BIGINT REFERENCES fin.households(id) ON DELETE CASCADE,
    owner_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    tax_year INTEGER NOT NULL CHECK (tax_year >= 2000 AND tax_year <= 2100),
    status TEXT NOT NULL DEFAULT 'planning'
        CHECK (status IN ('planning', 'preparing', 'filed')),
    filed_at TIMESTAMPTZ,
    filing_status TEXT NOT NULL DEFAULT 'mfj'
        CHECK (filing_status IN ('mfj', 'single', 'mfs', 'hoh')),
    dependents_count INTEGER NOT NULL DEFAULT 0 CHECK (dependents_count >= 0),
    target_federal_refund NUMERIC(12, 2) NOT NULL DEFAULT 1000.00,
    target_state_refund NUMERIC(12, 2) NOT NULL DEFAULT 500.00,
    never_owe BOOLEAN NOT NULL DEFAULT TRUE,
    about_narrative TEXT NOT NULL DEFAULT '',
    life_events JSONB NOT NULL DEFAULT '[]'::jsonb,
    home_cards JSONB NOT NULL DEFAULT '[]'::jsonb,
    federal_forms JSONB NOT NULL DEFAULT '[]'::jsonb,
    federal_verified BOOLEAN NOT NULL DEFAULT FALSE,
    w4_recommendations JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_tax_years_hh_year
    ON fin.tax_years(household_id, tax_year)
    WHERE household_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_tax_years_owner_year
    ON fin.tax_years(owner_user_id, tax_year)
    WHERE household_id IS NULL AND owner_user_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fin_tax_years_year_desc
    ON fin.tax_years(tax_year DESC);

CREATE TABLE IF NOT EXISTS fin.tax_year_states (
    id BIGSERIAL PRIMARY KEY,
    tax_year_id BIGINT NOT NULL REFERENCES fin.tax_years(id) ON DELETE CASCADE,
    state_code TEXT NOT NULL,
    state_name TEXT NOT NULL DEFAULT '',
    residency_type TEXT NOT NULL DEFAULT 'full_year'
        CHECK (residency_type IN ('full_year', 'part_year', 'non_resident')),
    start_date DATE,
    end_date DATE,
    is_estimated_dates BOOLEAN NOT NULL DEFAULT TRUE,
    target_refund NUMERIC(12, 2) NOT NULL DEFAULT 500.00,
    forms JSONB NOT NULL DEFAULT '[]'::jsonb,
    verified BOOLEAN NOT NULL DEFAULT FALSE,
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tax_year_id, state_code)
);

CREATE INDEX IF NOT EXISTS idx_fin_tax_year_states_year
    ON fin.tax_year_states(tax_year_id, sort_order, state_code);

CREATE TABLE IF NOT EXISTS fin.tax_cpa_documents (
    id BIGSERIAL PRIMARY KEY,
    tax_year_id BIGINT NOT NULL REFERENCES fin.tax_years(id) ON DELETE CASCADE,
    household_id BIGINT REFERENCES fin.households(id) ON DELETE CASCADE,
    doc_type TEXT NOT NULL DEFAULT 'other'
        CHECK (doc_type IN (
            'w2', '1099_int', '1099_div', '1099_b', '1099_nec',
            '1098', '5498', '529', 'childcare', 'prior_return', 'receipt', 'other'
        )),
    title TEXT NOT NULL,
    issuer_name TEXT NOT NULL DEFAULT '',
    account_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL,
    scope TEXT NOT NULL DEFAULT 'both'
        CHECK (scope IN ('federal', 'state', 'both')),
    state_code TEXT NOT NULL DEFAULT '',
    required BOOLEAN NOT NULL DEFAULT TRUE,
    status TEXT NOT NULL DEFAULT 'missing'
        CHECK (status IN ('missing', 'uploaded', 'parsed', 'verified')),
    file_name TEXT NOT NULL DEFAULT '',
    mime_type TEXT NOT NULL DEFAULT '',
    file_path TEXT NOT NULL DEFAULT '',
    extracted_data JSONB NOT NULL DEFAULT '{}'::jsonb,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_tax_cpa_documents_year_status
    ON fin.tax_cpa_documents(tax_year_id, status, required);
CREATE INDEX IF NOT EXISTS idx_fin_tax_cpa_documents_account
    ON fin.tax_cpa_documents(account_id);

CREATE TABLE IF NOT EXISTS fin.tax_ai_messages (
    id BIGSERIAL PRIMARY KEY,
    tax_year_id BIGINT NOT NULL REFERENCES fin.tax_years(id) ON DELETE CASCADE,
    user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    role TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
    content TEXT NOT NULL,
    actions_applied JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_tax_ai_messages_year_created
    ON fin.tax_ai_messages(tax_year_id, created_at ASC, id ASC);

COMMENT ON TABLE fin.tax_years IS 'Multi-year household/independent tax workspace storing filing targets, life events, AI-configurable home cards, Federal Form 1040/schedules, and W-4 recommendations.';
COMMENT ON TABLE fin.tax_year_states IS 'Multi-state tax return sub-tabs per tax year with residency dates, income split forms, and verification state.';
COMMENT ON TABLE fin.tax_cpa_documents IS 'Required & uploaded tax documents (W-2, 1099s, 1098, 5498, 529, prior returns) with AI-extracted box values.';
COMMENT ON TABLE fin.tax_ai_messages IS 'Year-scoped AI CPA conversation history and applied structured mutations.';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants)
ALTER TABLE fin.tax_years OWNER TO budget_owner;
ALTER TABLE fin.tax_year_states OWNER TO budget_owner;
ALTER TABLE fin.tax_cpa_documents OWNER TO budget_owner;
ALTER TABLE fin.tax_ai_messages OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.tax_ai_messages CASCADE;
DROP TABLE IF EXISTS fin.tax_cpa_documents CASCADE;
DROP TABLE IF EXISTS fin.tax_year_states CASCADE;
DROP TABLE IF EXISTS fin.tax_years CASCADE;
