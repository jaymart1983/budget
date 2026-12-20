-- migrate:up
-- V2 Income Paystub Breakdown and Multi-State Federal 1040 + Idaho/Utah Tax Estimator.

ALTER TABLE fin.income_sources
    ADD COLUMN IF NOT EXISTS employer_name TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS is_first_of_month BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN IF NOT EXISTS default_breakdown JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE fin.paystubs (
    id BIGSERIAL PRIMARY KEY,
    income_source_id BIGINT REFERENCES fin.income_sources(id) ON DELETE SET NULL,
    earner_name TEXT NOT NULL,
    employer_name TEXT NOT NULL DEFAULT '',
    pay_date DATE NOT NULL,
    period_start DATE,
    period_end DATE,
    gross_pay NUMERIC(14, 2) NOT NULL DEFAULT 0,
    pretax_deductions NUMERIC(14, 2) NOT NULL DEFAULT 0,
    federal_tax_withheld NUMERIC(14, 2) NOT NULL DEFAULT 0,
    state_tax_withheld NUMERIC(14, 2) NOT NULL DEFAULT 0,
    state_code TEXT NOT NULL DEFAULT 'ID',
    social_security_tax NUMERIC(14, 2) NOT NULL DEFAULT 0,
    medicare_tax NUMERIC(14, 2) NOT NULL DEFAULT 0,
    posttax_deductions NUMERIC(14, 2) NOT NULL DEFAULT 0,
    net_pay NUMERIC(14, 2) NOT NULL DEFAULT 0,
    trad_401k NUMERIC(14, 2) NOT NULL DEFAULT 0,
    roth_401k NUMERIC(14, 2) NOT NULL DEFAULT 0,
    employer_401k_match NUMERIC(14, 2) NOT NULL DEFAULT 0,
    hsa_employee NUMERIC(14, 2) NOT NULL DEFAULT 0,
    hsa_employer NUMERIC(14, 2) NOT NULL DEFAULT 0,
    fsa_dependent_care NUMERIC(14, 2) NOT NULL DEFAULT 0,
    health_insurance NUMERIC(14, 2) NOT NULL DEFAULT 0,
    bonus_pay NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ytd_gross NUMERIC(14, 2),
    ytd_federal_tax NUMERIC(14, 2),
    ytd_state_tax NUMERIC(14, 2),
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    is_estimated BOOLEAN NOT NULL DEFAULT FALSE,
    source TEXT NOT NULL DEFAULT 'manual'
        CHECK (source IN ('manual', 'camera_upload', 'pdf_upload', 'gmail', 'projected')),
    raw_extraction JSONB NOT NULL DEFAULT '{}'::jsonb,
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_paystubs_date ON fin.paystubs(pay_date DESC);

CREATE TABLE fin.paystub_lines (
    id BIGSERIAL PRIMARY KEY,
    paystub_id BIGINT NOT NULL REFERENCES fin.paystubs(id) ON DELETE CASCADE,
    section TEXT NOT NULL CHECK (section IN ('earning', 'pretax', 'tax', 'posttax', 'employer')),
    label TEXT NOT NULL,
    current_amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ytd_amount NUMERIC(14, 2)
);
CREATE INDEX idx_fin_paystub_lines_stub ON fin.paystub_lines(paystub_id);

CREATE TABLE fin.tax_year_profiles (
    id BIGSERIAL PRIMARY KEY,
    tax_year INT NOT NULL UNIQUE,
    filing_status TEXT NOT NULL DEFAULT 'mfj' CHECK (filing_status IN ('mfj', 'single', 'hoh', 'mfs')),
    dependents JSONB NOT NULL DEFAULT '[{"name":"Child 1","birth_year":2021}]'::jsonb,
    state_residency JSONB NOT NULL DEFAULT '[{"state":"ID","start_date":"2026-01-01","end_date":"2026-12-31","income_share":1.0}]'::jsonb,
    overrides JSONB NOT NULL DEFAULT '{}'::jsonb,
    notes TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE fin.tax_documents (
    id BIGSERIAL PRIMARY KEY,
    tax_year INT NOT NULL,
    form_type TEXT NOT NULL
        CHECK (form_type IN ('W-2', '1099-INT', '1099-DIV', '1099-B', '1099-NEC', '1099-MISC', '1098', '1098-E', '1098-T', '5498-SA', 'other')),
    issuer_name TEXT NOT NULL DEFAULT '',
    recipient_name TEXT NOT NULL DEFAULT '',
    state_code TEXT NOT NULL DEFAULT '',
    extracted_fields JSONB NOT NULL DEFAULT '{}'::jsonb,
    source TEXT NOT NULL DEFAULT 'manual',
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_tax_documents_year ON fin.tax_documents(tax_year);

CREATE TABLE fin.tax_adjustments (
    id BIGSERIAL PRIMARY KEY,
    tax_year INT NOT NULL,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    adjustment_type TEXT NOT NULL CHECK (adjustment_type IN (
        'pretax_401k', 'hsa_contrib', 'state_529', 'dependent_care_2441',
        'charitable', 'mortgage_interest', 'student_loan_interest',
        'other_deduction', 'other_credit', 'w4_extra_withholding'
    )),
    amount NUMERIC(14, 2) NOT NULL DEFAULT 0,
    state_code TEXT NOT NULL DEFAULT '',
    estimated_federal_savings NUMERIC(14, 2) NOT NULL DEFAULT 0,
    estimated_state_savings NUMERIC(14, 2) NOT NULL DEFAULT 0,
    is_applied BOOLEAN NOT NULL DEFAULT FALSE,
    source TEXT NOT NULL DEFAULT 'ai' CHECK (source IN ('ai', 'manual')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_tax_adjustments_year ON fin.tax_adjustments(tax_year);

ALTER TABLE fin.paystubs OWNER TO budget_owner;
ALTER TABLE fin.paystub_lines OWNER TO budget_owner;
ALTER TABLE fin.tax_year_profiles OWNER TO budget_owner;
ALTER TABLE fin.tax_documents OWNER TO budget_owner;
ALTER TABLE fin.tax_adjustments OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.tax_adjustments, fin.tax_documents, fin.tax_year_profiles,
    fin.paystub_lines, fin.paystubs CASCADE;

ALTER TABLE fin.income_sources
    DROP COLUMN IF EXISTS default_breakdown,
    DROP COLUMN IF EXISTS is_first_of_month,
    DROP COLUMN IF EXISTS employer_name;
