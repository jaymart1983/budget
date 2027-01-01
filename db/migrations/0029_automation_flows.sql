-- migrate:up
-- Multi-Flow Event Automation Engine (0029):
-- Household/user-scoped visual automation flows (Surplus Cashflow + Transaction Rules)
-- and deduplicated execution audit log preventing double-triggering across repeated syncs.

CREATE TABLE IF NOT EXISTS fin.automation_flows (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    household_id BIGINT REFERENCES fin.households(id) ON DELETE CASCADE,
    owner_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'transaction_rule'
        CHECK (kind IN ('surplus_cashflow', 'transaction_rule')),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    locked BOOLEAN NOT NULL DEFAULT FALSE,
    graph_json JSONB NOT NULL DEFAULT '{"version":1,"nodes":[],"edges":[]}'::jsonb,
    sort_order INTEGER NOT NULL DEFAULT 0,
    last_run_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_automation_flows_hh_sort
    ON fin.automation_flows(household_id, sort_order, created_at);
CREATE INDEX IF NOT EXISTS idx_fin_automation_flows_owner_sort
    ON fin.automation_flows(owner_user_id, sort_order, created_at)
    WHERE household_id IS NULL;

CREATE TABLE IF NOT EXISTS fin.automation_flow_runs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    flow_id UUID NOT NULL REFERENCES fin.automation_flows(id) ON DELETE CASCADE,
    transaction_id BIGINT REFERENCES fin.transactions(id) ON DELETE SET NULL,
    status TEXT NOT NULL
        CHECK (status IN ('matched', 'executed', 'skipped', 'error', 'dry_run')),
    summary TEXT NOT NULL DEFAULT '',
    details JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Strict per-transaction deduplication: a transaction can NEVER double-trigger
-- live SMS/Email/mutation actions for the same flow across repeated syncs.
CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_automation_flow_runs_dedup
    ON fin.automation_flow_runs(flow_id, transaction_id)
    WHERE transaction_id IS NOT NULL AND status = 'executed';

CREATE INDEX IF NOT EXISTS idx_fin_automation_flow_runs_flow_created
    ON fin.automation_flow_runs(flow_id, created_at DESC);

COMMENT ON TABLE fin.automation_flows IS 'Multi-tab Node-RED automation flows (locked surplus_cashflow engine + custom transaction_rule automations).';
COMMENT ON TABLE fin.automation_flow_runs IS 'Execution audit trail and per-(flow, transaction) deduplication lock for transaction automation flows.';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants)
ALTER TABLE fin.automation_flows OWNER TO budget_owner;
ALTER TABLE fin.automation_flow_runs OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.automation_flow_runs CASCADE;
DROP TABLE IF EXISTS fin.automation_flows CASCADE;
