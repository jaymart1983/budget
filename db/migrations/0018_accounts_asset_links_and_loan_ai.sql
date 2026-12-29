-- migrate:up
-- Additive schema for dedicated /accounts management, physical asset <-> loan account linking,
-- generalized loan P&I amortization estimation across all loan types, and multi-doc AI account updates.

-- 1. Account metadata for last-4 matching & direct physical asset linkage
ALTER TABLE fin.accounts
    ADD COLUMN IF NOT EXISTS last_four TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS linked_asset_id BIGINT REFERENCES fin.accounts(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_fin_accounts_linked_asset
    ON fin.accounts(linked_asset_id)
    WHERE linked_asset_id IS NOT NULL;

COMMENT ON COLUMN fin.accounts.last_four IS 'Optional last 4 digits of account/card/loan number for display and AI statement matching.';
COMMENT ON COLUMN fin.accounts.linked_asset_id IS 'Optional primary physical asset account (real_estate/vehicle) linked to this loan/liability account.';

-- 2. Normalized Asset <-> Loan Account link table (supports multiple loans per physical asset, e.g. Mortgage + HELOC)
CREATE TABLE IF NOT EXISTS fin.asset_account_links (
    id BIGSERIAL PRIMARY KEY,
    asset_account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    loan_account_id BIGINT NOT NULL REFERENCES fin.accounts(id) ON DELETE CASCADE,
    relationship TEXT NOT NULL DEFAULT 'loan'
        CHECK (relationship IN ('mortgage', 'auto_loan', 'heloc', 'personal_loan', 'loan', 'other')),
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (asset_account_id, loan_account_id),
    CHECK (asset_account_id <> loan_account_id)
);

CREATE INDEX IF NOT EXISTS idx_fin_asset_links_asset ON fin.asset_account_links(asset_account_id);
CREATE INDEX IF NOT EXISTS idx_fin_asset_links_loan ON fin.asset_account_links(loan_account_id);

COMMENT ON TABLE fin.asset_account_links IS 'Links physical assets (homes, vehicles, trailers) to associated financial loan/mortgage/HELOC accounts for Net Equity calculation.';
COMMENT ON COLUMN fin.asset_account_links.asset_account_id IS 'FK to fin.accounts representing the physical asset.';
COMMENT ON COLUMN fin.asset_account_links.loan_account_id IS 'FK to fin.accounts representing the linked liability/loan account.';
COMMENT ON COLUMN fin.asset_account_links.relationship IS 'Loan relationship type (mortgage, auto_loan, heloc, personal_loan, loan, other).';

-- 3. Generalized loan P&I estimation & amortization fields on fin.debt_profiles (building on 0015_mortgage_piti_amortize.sql)
ALTER TABLE fin.debt_profiles
    ADD COLUMN IF NOT EXISTS loan_type TEXT NOT NULL DEFAULT 'other'
        CHECK (loan_type IN ('mortgage', 'auto', 'personal', 'student', 'heloc', 'credit_card', 'other')),
    ADD COLUMN IF NOT EXISTS original_principal NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS term_months INT,
    ADD COLUMN IF NOT EXISTS origination_date DATE,
    ADD COLUMN IF NOT EXISTS next_due_date DATE,
    ADD COLUMN IF NOT EXISTS extra_principal_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS estimate_pi_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS last_statement_date DATE,
    ADD COLUMN IF NOT EXISTS last_principal_amount NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS last_interest_amount NUMERIC(14, 2);

COMMENT ON COLUMN fin.debt_profiles.loan_type IS 'Generalized loan classification (mortgage, auto, personal, student, heloc, credit_card, other).';
COMMENT ON COLUMN fin.debt_profiles.original_principal IS 'Original loan principal amount at origination.';
COMMENT ON COLUMN fin.debt_profiles.term_months IS 'Original amortization term in months.';
COMMENT ON COLUMN fin.debt_profiles.origination_date IS 'Loan origination/start date.';
COMMENT ON COLUMN fin.debt_profiles.next_due_date IS 'Next scheduled payment due date.';
COMMENT ON COLUMN fin.debt_profiles.extra_principal_monthly IS 'Optional recurring extra monthly principal payment.';
COMMENT ON COLUMN fin.debt_profiles.estimate_pi_enabled IS 'When true, automatically estimate principal and interest splits for projections and ledger/debt views.';
COMMENT ON COLUMN fin.debt_profiles.last_statement_date IS 'As-of date of the most recent parsed or entered statement.';
COMMENT ON COLUMN fin.debt_profiles.last_principal_amount IS 'Most recent statement principal paid amount.';
COMMENT ON COLUMN fin.debt_profiles.last_interest_amount IS 'Most recent statement interest paid amount.';

-- 4. Least-privilege 5-role grants on fin schema (zero auth grants to readonly/explorer)
ALTER TABLE fin.asset_account_links OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE fin.asset_account_links TO budget_app, budget_worker;
GRANT USAGE, SELECT ON SEQUENCE fin.asset_account_links_id_seq TO budget_app, budget_worker;
GRANT SELECT ON TABLE fin.asset_account_links TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.asset_account_links CASCADE;

ALTER TABLE fin.debt_profiles
    DROP COLUMN IF EXISTS last_interest_amount,
    DROP COLUMN IF EXISTS last_principal_amount,
    DROP COLUMN IF EXISTS last_statement_date,
    DROP COLUMN IF EXISTS estimate_pi_enabled,
    DROP COLUMN IF EXISTS extra_principal_monthly,
    DROP COLUMN IF EXISTS next_due_date,
    DROP COLUMN IF EXISTS origination_date,
    DROP COLUMN IF EXISTS term_months,
    DROP COLUMN IF EXISTS original_principal,
    DROP COLUMN IF EXISTS loan_type;

DROP INDEX IF EXISTS fin.idx_fin_accounts_linked_asset;

ALTER TABLE fin.accounts
    DROP COLUMN IF EXISTS linked_asset_id,
    DROP COLUMN IF EXISTS last_four;
