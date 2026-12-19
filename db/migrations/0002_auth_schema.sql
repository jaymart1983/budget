-- migrate:up
-- Federated Google OIDC, PWA sessions, OAuth 2.1 Authorization Server, and Personal Access Tokens
-- per homelab-ops/docs/auth-spec.md.

CREATE TABLE auth.users (
    id BIGSERIAL PRIMARY KEY,
    google_sub TEXT UNIQUE,
    email TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    avatar_url TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_login_at TIMESTAMPTZ
);

CREATE TABLE auth.sessions (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_auth_sessions_user ON auth.sessions(user_id);

CREATE TABLE auth.oidc_transactions (
    state_hash TEXT PRIMARY KEY,
    nonce_hash TEXT NOT NULL,
    code_verifier TEXT NOT NULL,
    next_path TEXT NOT NULL DEFAULT '/',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ
);

CREATE TABLE auth.device_login_codes (
    code_hash TEXT PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ
);

CREATE TABLE auth.oauth_clients (
    id BIGSERIAL PRIMARY KEY,
    client_id TEXT NOT NULL UNIQUE,
    client_name TEXT NOT NULL,
    client_kind TEXT NOT NULL DEFAULT 'mcp_other' CHECK (client_kind IN ('gemini', 'claude', 'public', 'mcp_other')),
    secret_hash TEXT,
    redirect_uris TEXT[] NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'pending', 'disabled')),
    created_by BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ
);

CREATE TABLE auth.oauth_codes (
    code_hash TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES auth.oauth_clients(client_id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    scopes TEXT[] NOT NULL,
    resource TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    code_challenge_method TEXT NOT NULL DEFAULT 'S256',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ
);

CREATE TABLE auth.oauth_tokens (
    id BIGSERIAL PRIMARY KEY,
    grant_id UUID NOT NULL,
    client_id TEXT NOT NULL REFERENCES auth.oauth_clients(client_id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    token_type TEXT NOT NULL CHECK (token_type IN ('access', 'refresh')),
    token_hash TEXT NOT NULL UNIQUE,
    scopes TEXT[] NOT NULL,
    resource TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);
CREATE INDEX idx_auth_oauth_tokens_grant ON auth.oauth_tokens(grant_id);
CREATE INDEX idx_auth_oauth_tokens_client ON auth.oauth_tokens(client_id);

CREATE TABLE auth.personal_access_tokens (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_prefix TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    scopes TEXT[] NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

CREATE TABLE auth.registration_window (
    id SMALLINT PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    opened_by BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    opened_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    max_clients INT NOT NULL DEFAULT 1,
    registered_count INT NOT NULL DEFAULT 0
);
INSERT INTO auth.registration_window (id) VALUES (1) ON CONFLICT DO NOTHING;

CREATE TABLE auth.audit_log (
    id BIGSERIAL PRIMARY KEY,
    event_type TEXT NOT NULL,
    user_id BIGINT REFERENCES auth.users(id) ON DELETE SET NULL,
    actor_email TEXT NOT NULL DEFAULT '',
    client_id TEXT NOT NULL DEFAULT '',
    ip_address TEXT NOT NULL DEFAULT '',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_auth_audit_created ON auth.audit_log(created_at DESC);

ALTER TABLE auth.users OWNER TO budget_owner;
ALTER TABLE auth.sessions OWNER TO budget_owner;
ALTER TABLE auth.oidc_transactions OWNER TO budget_owner;
ALTER TABLE auth.device_login_codes OWNER TO budget_owner;
ALTER TABLE auth.oauth_clients OWNER TO budget_owner;
ALTER TABLE auth.oauth_codes OWNER TO budget_owner;
ALTER TABLE auth.oauth_tokens OWNER TO budget_owner;
ALTER TABLE auth.personal_access_tokens OWNER TO budget_owner;
ALTER TABLE auth.registration_window OWNER TO budget_owner;
ALTER TABLE auth.audit_log OWNER TO budget_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA auth TO budget_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA auth TO budget_app;
GRANT SELECT ON ALL TABLES IN SCHEMA auth TO budget_backup;

-- migrate:down
DROP TABLE IF EXISTS auth.audit_log, auth.registration_window, auth.personal_access_tokens,
    auth.oauth_tokens, auth.oauth_codes, auth.oauth_clients, auth.device_login_codes,
    auth.oidc_transactions, auth.sessions, auth.users CASCADE;
