-- migrate:up
-- V2 Unified AI Document Intake Queue (Camera/PDF/Gmail) and Dual-Account Gmail Connections (IMAP App Password or OAuth).

ALTER TABLE ops.ai_insights DROP CONSTRAINT IF EXISTS ai_insights_kind_check;
ALTER TABLE ops.ai_insights ADD CONSTRAINT ai_insights_kind_check CHECK (
    kind IN (
        'savings', 'bill_creep', 'subscription', 'anomaly', 'unit_price',
        'monthly_digest', 'general', 'tax_strategy', 'retirement_review',
        'budget_review', 'asset_valuation'
    )
);

CREATE TABLE ops.gmail_connections (
    id BIGSERIAL PRIMARY KEY,
    account_slot SMALLINT NOT NULL UNIQUE CHECK (account_slot IN (1, 2)),
    email_address TEXT NOT NULL,
    display_label TEXT NOT NULL DEFAULT '',
    auth_mode TEXT NOT NULL DEFAULT 'imap_app_password'
        CHECK (auth_mode IN ('imap_app_password', 'gmail_oauth')),
    credentials_encrypted TEXT NOT NULL DEFAULT '',
    gmail_label TEXT NOT NULL DEFAULT 'Budget',
    search_query TEXT NOT NULL DEFAULT '',
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    last_synced_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE ops.intake_documents (
    id BIGSERIAL PRIMARY KEY,
    source TEXT NOT NULL DEFAULT 'upload' CHECK (source IN ('camera', 'upload', 'gmail')),
    hint_type TEXT NOT NULL DEFAULT 'auto'
        CHECK (hint_type IN ('auto', 'paystub', 'receipt', 'tax_form', 'bill_statement')),
    detected_type TEXT NOT NULL DEFAULT 'pending',
    filename TEXT NOT NULL DEFAULT '',
    mime_type TEXT NOT NULL DEFAULT '',
    file_bytes_b64 TEXT NOT NULL DEFAULT '',
    raw_text TEXT NOT NULL DEFAULT '',
    user_instructions TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'processing', 'needs_review', 'applied', 'failed')),
    extracted_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    confidence NUMERIC(5, 4),
    error_message TEXT NOT NULL DEFAULT '',
    target_table TEXT NOT NULL DEFAULT '',
    target_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_ops_intake_docs_status ON ops.intake_documents(status, created_at DESC);

CREATE TABLE ops.gmail_ingested_messages (
    id BIGSERIAL PRIMARY KEY,
    connection_id BIGINT NOT NULL REFERENCES ops.gmail_connections(id) ON DELETE CASCADE,
    external_message_id TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    sender TEXT NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ,
    intake_document_id BIGINT REFERENCES ops.intake_documents(id) ON DELETE SET NULL,
    status TEXT NOT NULL DEFAULT 'ingested',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (connection_id, external_message_id)
);

ALTER TABLE ops.gmail_connections OWNER TO budget_owner;
ALTER TABLE ops.intake_documents OWNER TO budget_owner;
ALTER TABLE ops.gmail_ingested_messages OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ops.gmail_connections, ops.intake_documents, ops.gmail_ingested_messages
    TO budget_app, budget_worker;
GRANT USAGE, SELECT ON SEQUENCE ops.gmail_connections_id_seq, ops.intake_documents_id_seq, ops.gmail_ingested_messages_id_seq
    TO budget_app, budget_worker;
-- budget_readonly MUST NEVER read ops.gmail_connections (encrypted credentials).
GRANT SELECT ON ALL TABLES IN SCHEMA ops TO budget_backup;

-- migrate:down
DROP TABLE IF EXISTS ops.gmail_ingested_messages, ops.intake_documents, ops.gmail_connections CASCADE;

ALTER TABLE ops.ai_insights DROP CONSTRAINT IF EXISTS ai_insights_kind_check;
ALTER TABLE ops.ai_insights ADD CONSTRAINT ai_insights_kind_check CHECK (
    kind IN ('savings', 'bill_creep', 'subscription', 'anomaly', 'unit_price', 'monthly_digest', 'general')
);
