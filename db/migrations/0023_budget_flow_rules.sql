-- migrate:up
-- Interactive Visual Budget Flow & Rules Engine (Node-RED wire-style IF/THEN rules)
-- Persists graph topology (nodes/wires/positions) and compiled live rule parameters
-- that directly drive Budget Home calculations, settlement clearing, and auto-matching.

CREATE TABLE IF NOT EXISTS fin.budget_flows (
    id BIGSERIAL PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE DEFAULT 'default',
    name TEXT NOT NULL DEFAULT 'Household Cashflow Engine',
    graph_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    rules_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_budget_flows_active ON fin.budget_flows(is_active, updated_at DESC);

COMMENT ON TABLE fin.budget_flows IS 'Persisted visual IF/THEN node-and-wire cashflow graphs and compiled live budget rules driving Budget Home surplus, credit card payment split, checking cushion, settlement auto-clear threshold, and auto-match tolerance.';
COMMENT ON COLUMN fin.budget_flows.graph_json IS 'Node-RED style visual node positions, types, configs, and directed wire edges.';
COMMENT ON COLUMN fin.budget_flows.rules_json IS 'Compiled live parameters extracted from graph_json consumed directly by Budget Home and ledger auto-matching.';

-- Strict 5-role least-privilege grants on fin schema (zero auth grants to readonly/explorer)
ALTER TABLE fin.budget_flows OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP TABLE IF EXISTS fin.budget_flows CASCADE;
