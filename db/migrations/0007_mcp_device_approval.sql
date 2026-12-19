-- migrate:up
-- RFC 8628-compatible 1-click MCP Device Approval Flow: clicking Approve mints a scoped bg_pat_... key
-- automatically and hands it once to the polling MCP client with zero manual copy/paste.

CREATE TABLE auth.mcp_device_requests (
    id BIGSERIAL PRIMARY KEY,
    device_code_hash TEXT NOT NULL UNIQUE,
    user_code TEXT NOT NULL UNIQUE,
    client_name TEXT NOT NULL,
    requested_scopes TEXT[] NOT NULL,
    approved_scopes TEXT[],
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'approved', 'denied', 'consumed', 'expired')),
    user_id BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    pat_id BIGINT REFERENCES auth.personal_access_tokens(id) ON DELETE SET NULL,
    encrypted_token TEXT,
    client_ip TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    approved_at TIMESTAMPTZ,
    consumed_at TIMESTAMPTZ
);

CREATE INDEX idx_auth_mcp_device_status_exp ON auth.mcp_device_requests(status, expires_at DESC);

ALTER TABLE auth.mcp_device_requests OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.mcp_device_requests TO budget_app;
GRANT USAGE, SELECT ON SEQUENCE auth.mcp_device_requests_id_seq TO budget_app;
GRANT SELECT ON auth.mcp_device_requests TO budget_backup;
-- budget_readonly intentionally receives ZERO privileges on schema auth.

-- migrate:down
DROP TABLE IF EXISTS auth.mcp_device_requests;
