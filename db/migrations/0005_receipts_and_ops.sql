-- migrate:up
-- Granular receipt & line-item intelligence, background sync runs, AI insights, MCP audit, push & settings.

CREATE TABLE fin.receipts (
    id BIGSERIAL PRIMARY KEY,
    merchant_name TEXT NOT NULL,
    receipt_date DATE NOT NULL,
    receipt_time TIME,
    subtotal NUMERIC(14, 2),
    tax NUMERIC(14, 2),
    tip NUMERIC(14, 2),
    total NUMERIC(14, 2) NOT NULL,
    payment_method TEXT NOT NULL DEFAULT '',
    card_last4 TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'gemini_mcp' CHECK (source IN ('gemini_mcp', 'pwa_upload', 'gemini_api', 'manual')),
    source_photo_ref TEXT UNIQUE,
    content_hash TEXT UNIQUE,
    matched_transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    match_confidence NUMERIC(5, 4),
    status TEXT NOT NULL DEFAULT 'parsed' CHECK (status IN ('pending_parse', 'parsed', 'matched', 'needs_review')),
    notes TEXT NOT NULL DEFAULT '',
    raw_extraction JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_receipts_date ON fin.receipts(receipt_date DESC);
CREATE INDEX idx_fin_receipts_tx ON fin.receipts(matched_transaction_id);

CREATE TABLE fin.receipt_items (
    id BIGSERIAL PRIMARY KEY,
    receipt_id BIGINT NOT NULL REFERENCES fin.receipts(id) ON DELETE CASCADE,
    raw_name TEXT NOT NULL,
    normalized_name TEXT NOT NULL DEFAULT '',
    quantity NUMERIC(12, 4) NOT NULL DEFAULT 1,
    unit TEXT NOT NULL DEFAULT 'ea',
    unit_price NUMERIC(14, 4),
    line_total NUMERIC(14, 2) NOT NULL,
    category_id BIGINT REFERENCES fin.categories(id) ON DELETE SET NULL,
    category_hint TEXT NOT NULL DEFAULT '',
    is_taxable BOOLEAN,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_fin_receipt_items_receipt ON fin.receipt_items(receipt_id);
CREATE INDEX idx_fin_receipt_items_name_trgm ON fin.receipt_items USING gin (normalized_name gin_trgm_ops);

CREATE TABLE ops.sync_runs (
    id BIGSERIAL PRIMARY KEY,
    provider TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed')),
    accounts_synced INT NOT NULL DEFAULT 0,
    transactions_added INT NOT NULL DEFAULT 0,
    transactions_updated INT NOT NULL DEFAULT 0,
    bills_matched INT NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);
CREATE INDEX idx_ops_sync_runs_started ON ops.sync_runs(started_at DESC);

CREATE TABLE ops.ai_insights (
    id BIGSERIAL PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('savings', 'bill_creep', 'subscription', 'anomaly', 'unit_price', 'monthly_digest', 'general')),
    severity TEXT NOT NULL DEFAULT 'info' CHECK (severity IN ('info', 'tip', 'warning', 'alert')),
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    estimated_monthly_savings NUMERIC(14, 2),
    source TEXT NOT NULL DEFAULT 'gemini_api' CHECK (source IN ('gemini_api', 'gemini_mcp', 'reconciler')),
    is_read BOOLEAN NOT NULL DEFAULT FALSE,
    is_dismissed BOOLEAN NOT NULL DEFAULT FALSE,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_ops_ai_insights_created ON ops.ai_insights(created_at DESC);

CREATE TABLE ops.mcp_calls (
    id BIGSERIAL PRIMARY KEY,
    tool_name TEXT NOT NULL,
    user_id BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    client_id TEXT NOT NULL DEFAULT '',
    auth_kind TEXT NOT NULL DEFAULT 'oauth',
    status TEXT NOT NULL DEFAULT 'ok',
    duration_ms INT NOT NULL DEFAULT 0,
    error_message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_ops_mcp_calls_created ON ops.mcp_calls(created_at DESC);

CREATE TABLE ops.push_subscriptions (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth_key TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE ops.kv_settings (
    key TEXT PRIMARY KEY,
    value_encrypted TEXT NOT NULL,
    is_secret BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE fin.receipts OWNER TO budget_owner;
ALTER TABLE fin.receipt_items OWNER TO budget_owner;
ALTER TABLE ops.sync_runs OWNER TO budget_owner;
ALTER TABLE ops.ai_insights OWNER TO budget_owner;
ALTER TABLE ops.mcp_calls OWNER TO budget_owner;
ALTER TABLE ops.push_subscriptions OWNER TO budget_owner;
ALTER TABLE ops.kv_settings OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON fin.receipts, fin.receipt_items TO budget_app, budget_worker;
GRANT USAGE, SELECT ON SEQUENCE fin.receipts_id_seq, fin.receipt_items_id_seq TO budget_app, budget_worker;
GRANT SELECT ON fin.receipts, fin.receipt_items TO budget_readonly, budget_backup;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ops TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ops TO budget_app, budget_worker;
-- budget_readonly gets read access only to non-secret ops tables (NEVER ops.kv_settings!)
GRANT SELECT ON ops.sync_runs, ops.ai_insights TO budget_readonly;
GRANT SELECT ON ALL TABLES IN SCHEMA ops TO budget_backup;

-- migrate:down
DROP TABLE IF EXISTS ops.kv_settings, ops.push_subscriptions, ops.mcp_calls,
    ops.ai_insights, ops.sync_runs, fin.receipt_items, fin.receipts CASCADE;
