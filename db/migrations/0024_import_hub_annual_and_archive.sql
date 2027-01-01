-- migrate:up
-- 1. Account auto-archiving support for SimpleFIN removed accounts
-- 2. Annual budget due_month support (replacing monthly 1/12th sinking-fund proration)
-- 3. Unified AI /import multi-file & interactive chat sessions

ALTER TABLE fin.accounts
    ADD COLUMN IF NOT EXISTS is_archived BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_fin_accounts_active_archived
    ON fin.accounts(is_active, is_archived);

COMMENT ON COLUMN fin.accounts.is_archived IS 'True when an account is archived (including automatic archival when absent from an error-free SimpleFIN sync).';

ALTER TABLE fin.recurring_bills
    ADD COLUMN IF NOT EXISTS due_month SMALLINT
        CHECK (due_month IS NULL OR (due_month >= 1 AND due_month <= 12));

UPDATE fin.recurring_bills
SET due_month = EXTRACT(MONTH FROM renewal_date)::SMALLINT
WHERE due_month IS NULL AND renewal_date IS NOT NULL;

ALTER TABLE fin.monthly_budget_lines
    ADD COLUMN IF NOT EXISTS due_month SMALLINT
        CHECK (due_month IS NULL OR (due_month >= 1 AND due_month <= 12));

ALTER TABLE fin.alternate_budget_items
    ADD COLUMN IF NOT EXISTS due_month SMALLINT
        CHECK (due_month IS NULL OR (due_month >= 1 AND due_month <= 12));

COMMENT ON COLUMN fin.recurring_bills.due_month IS 'Calendar due month (1=Jan..12=Dec) for Annual budget items; auto-injected in full into that due month only (zero 1/12th sinking-fund proration).';

CREATE TABLE IF NOT EXISTS fin.import_sessions (
    id BIGSERIAL PRIMARY KEY,
    title TEXT NOT NULL DEFAULT 'Document Import',
    status TEXT NOT NULL DEFAULT 'review'
        CHECK (status IN ('review', 'applied', 'dismissed')),
    doc_class TEXT NOT NULL DEFAULT 'general',
    target_section TEXT NOT NULL DEFAULT 'ledger',
    files_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    extracted_text TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    proposed_changes_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    messages_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    applied_result_json JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_import_sessions_updated
    ON fin.import_sessions(updated_at DESC);

COMMENT ON TABLE fin.import_sessions IS 'Unified AI /import sessions storing uploaded file metadata, parsed document context, interactive AI chat history, and structured proposed changes across Budget sections.';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants)
ALTER TABLE fin.import_sessions OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.import_sessions CASCADE;

ALTER TABLE fin.alternate_budget_items
    DROP COLUMN IF EXISTS due_month;

ALTER TABLE fin.monthly_budget_lines
    DROP COLUMN IF EXISTS due_month;

ALTER TABLE fin.recurring_bills
    DROP COLUMN IF EXISTS due_month;

DROP INDEX IF EXISTS idx_fin_accounts_active_archived;
ALTER TABLE fin.accounts
    DROP COLUMN IF EXISTS is_archived;
