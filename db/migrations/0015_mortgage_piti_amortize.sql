-- migrate:up

-- PITI breakdown fields on fin.debt_profiles for accurate mortgage/loan auto-amortization
-- and AI mortgage statement reconciliation.
ALTER TABLE fin.debt_profiles
    ADD COLUMN IF NOT EXISTS escrow_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS pmi_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS escrow_balance NUMERIC(14, 2),
    ADD COLUMN IF NOT EXISTS property_tax_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS insurance_monthly NUMERIC(14, 2) NOT NULL DEFAULT 0;

-- Track escrow portion and allow statement_upload reconciliations on fin.debt_reconciliations.
ALTER TABLE fin.debt_reconciliations
    ADD COLUMN IF NOT EXISTS escrow_paid NUMERIC(14, 2);

ALTER TABLE fin.debt_reconciliations
    DROP CONSTRAINT IF EXISTS debt_reconciliations_kind_check;

ALTER TABLE fin.debt_reconciliations
    ADD CONSTRAINT debt_reconciliations_kind_check
    CHECK (kind IN ('auto_payment', 'manual_reconcile', 'statement_upload'));

-- migrate:down
ALTER TABLE fin.debt_reconciliations
    DROP CONSTRAINT IF EXISTS debt_reconciliations_kind_check;

ALTER TABLE fin.debt_reconciliations
    ADD CONSTRAINT debt_reconciliations_kind_check
    CHECK (kind IN ('auto_payment', 'manual_reconcile'));

ALTER TABLE fin.debt_reconciliations
    DROP COLUMN IF EXISTS escrow_paid;

ALTER TABLE fin.debt_profiles
    DROP COLUMN IF EXISTS insurance_monthly,
    DROP COLUMN IF EXISTS property_tax_monthly,
    DROP COLUMN IF EXISTS escrow_balance,
    DROP COLUMN IF EXISTS pmi_monthly,
    DROP COLUMN IF EXISTS escrow_monthly;
