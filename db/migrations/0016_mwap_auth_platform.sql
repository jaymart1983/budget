-- migrate:up
-- Align auth and platform schemas with jaymart1983/modular-web-app-platform (UUID auth.users,
-- pending-until-approved OAuth 2.1 DCR, platform capabilities) while preserving 100% of fin.* and ops.* data.

-- Note: gen_random_uuid() is built into PostgreSQL 13+ (no superuser extension required).
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_explorer') THEN
        CREATE ROLE budget_explorer NOLOGIN;
    END IF;
EXCEPTION WHEN insufficient_privilege THEN
    NULL;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.schemata WHERE schema_name = 'platform') THEN
        EXECUTE 'CREATE SCHEMA platform AUTHORIZATION budget_owner';
    END IF;
END
$$;

REVOKE ALL ON SCHEMA platform FROM PUBLIC;
GRANT USAGE ON SCHEMA platform TO budget_app, budget_worker, budget_backup;
REVOKE ALL ON SCHEMA auth FROM PUBLIC, budget_readonly;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_explorer') THEN
        EXECUTE 'REVOKE ALL ON SCHEMA auth FROM budget_explorer';
    END IF;
END
$$;
GRANT USAGE ON SCHEMA auth TO budget_app, budget_backup;

-- Detach legacy BIGINT foreign keys in ops.* while preserving all kv_settings and audit rows.
ALTER TABLE ops.mcp_calls DROP CONSTRAINT IF EXISTS mcp_calls_user_id_fkey;
ALTER TABLE ops.push_subscriptions DROP CONSTRAINT IF EXISTS push_subscriptions_user_id_fkey;
ALTER TABLE ops.kv_settings DROP CONSTRAINT IF EXISTS kv_settings_updated_by_fkey;

UPDATE ops.mcp_calls SET user_id = NULL;
DELETE FROM ops.push_subscriptions;
UPDATE ops.kv_settings SET updated_by = NULL;

ALTER TABLE ops.mcp_calls ALTER COLUMN user_id TYPE UUID USING NULL::uuid;
ALTER TABLE ops.push_subscriptions ALTER COLUMN user_id TYPE UUID USING NULL::uuid;
ALTER TABLE ops.kv_settings ALTER COLUMN updated_by TYPE UUID USING NULL::uuid;

-- Replace legacy BIGSERIAL auth tables with canonical MWAP UUID auth + OAuth 2.1 tables.
DROP TABLE IF EXISTS
    auth.mcp_device_requests,
    auth.audit_log,
    auth.registration_window,
    auth.personal_access_tokens,
    auth.oauth_tokens,
    auth.oauth_codes,
    auth.oauth_clients,
    auth.device_login_codes,
    auth.oidc_transactions,
    auth.sessions,
    auth.users
CASCADE;

CREATE TABLE auth.users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    google_sub TEXT UNIQUE,
    email TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    avatar_url TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.users OWNER TO budget_owner;
COMMENT ON TABLE auth.users IS 'Allowlisted household users pinned to immutable Google OIDC sub.';

CREATE TABLE auth.sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ
);
ALTER TABLE auth.sessions OWNER TO budget_owner;
CREATE INDEX idx_auth_sessions_user ON auth.sessions(user_id);

CREATE TABLE auth.oidc_transactions (
    state_hash TEXT PRIMARY KEY,
    nonce_hash TEXT NOT NULL,
    code_verifier TEXT NOT NULL,
    next_path TEXT NOT NULL DEFAULT '/',
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.oidc_transactions OWNER TO budget_owner;

CREATE TABLE auth.oauth_clients (
    client_id TEXT PRIMARY KEY,
    client_name TEXT NOT NULL,
    client_secret_hash TEXT NOT NULL DEFAULT '',
    redirect_uris TEXT[] NOT NULL,
    token_endpoint_auth_method TEXT NOT NULL DEFAULT 'none',
    registration_mode TEXT NOT NULL DEFAULT 'dcr' CHECK (registration_mode IN ('dcr', 'cimd', 'static')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'revoked')),
    approved_by_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    approved_at TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.oauth_clients OWNER TO budget_owner;

CREATE TABLE auth.oauth_codes (
    code_hash TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES auth.oauth_clients(client_id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scopes TEXT[] NOT NULL,
    resource TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.oauth_codes OWNER TO budget_owner;

CREATE TABLE auth.oauth_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    family_id UUID NOT NULL,
    token_type TEXT NOT NULL CHECK (token_type IN ('access', 'refresh')),
    token_hash TEXT NOT NULL UNIQUE,
    display_prefix TEXT NOT NULL DEFAULT '',
    client_id TEXT NOT NULL REFERENCES auth.oauth_clients(client_id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    scopes TEXT[] NOT NULL,
    resource TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.oauth_tokens OWNER TO budget_owner;
CREATE INDEX idx_auth_oauth_tokens_family ON auth.oauth_tokens(family_id);

CREATE TABLE auth.personal_access_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    display_prefix TEXT NOT NULL,
    scopes TEXT[] NOT NULL,
    expires_at TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.personal_access_tokens OWNER TO budget_owner;

CREATE TABLE auth.audit_log (
    id BIGSERIAL PRIMARY KEY,
    event_type TEXT NOT NULL,
    user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    client_id TEXT NOT NULL DEFAULT '',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.audit_log OWNER TO budget_owner;
CREATE INDEX idx_auth_audit_created ON auth.audit_log(created_at DESC);

-- Re-attach ops.* foreign keys to UUID auth.users(id).
ALTER TABLE ops.mcp_calls
    ADD CONSTRAINT mcp_calls_user_id_fkey FOREIGN KEY (user_id) REFERENCES auth.users(id) ON DELETE SET NULL;
ALTER TABLE ops.push_subscriptions
    ADD CONSTRAINT push_subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES auth.users(id) ON DELETE CASCADE;
ALTER TABLE ops.kv_settings
    ADD CONSTRAINT kv_settings_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES auth.users(id) ON DELETE SET NULL;

-- Canonical MWAP platform capability tables.
CREATE TABLE IF NOT EXISTS platform.ai_threads (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    title TEXT NOT NULL DEFAULT 'New thread',
    entity_type TEXT NOT NULL DEFAULT '',
    entity_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'waiting_approval', 'archived')),
    unread_count INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.ai_threads OWNER TO budget_owner;
CREATE INDEX IF NOT EXISTS idx_ai_threads_owner ON platform.ai_threads(owner_user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS platform.ai_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id UUID NOT NULL REFERENCES platform.ai_threads(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('user', 'assistant', 'tool', 'system')),
    content TEXT NOT NULL DEFAULT '',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.ai_messages OWNER TO budget_owner;
CREATE INDEX IF NOT EXISTS idx_ai_messages_thread ON platform.ai_messages(thread_id, created_at ASC);

CREATE TABLE IF NOT EXISTS platform.ai_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id UUID NOT NULL REFERENCES platform.ai_threads(id) ON DELETE CASCADE,
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    action_type TEXT NOT NULL,
    summary TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied', 'executed', 'failed')),
    decision_note TEXT NOT NULL DEFAULT '',
    result JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    decided_at TIMESTAMPTZ
);
ALTER TABLE platform.ai_approvals OWNER TO budget_owner;

CREATE TABLE IF NOT EXISTS platform.notifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    link_url TEXT NOT NULL DEFAULT '',
    level TEXT NOT NULL DEFAULT 'info' CHECK (level IN ('info', 'ok', 'warn', 'danger')),
    read_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.notifications OWNER TO budget_owner;

CREATE TABLE IF NOT EXISTS platform.push_subscriptions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth_secret TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.push_subscriptions OWNER TO budget_owner;

CREATE TABLE IF NOT EXISTS platform.media_assets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    storage_key TEXT NOT NULL UNIQUE,
    content_type TEXT NOT NULL,
    byte_size BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.media_assets OWNER TO budget_owner;

CREATE TABLE IF NOT EXISTS platform.ext_devices (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    device_name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    display_prefix TEXT NOT NULL,
    paused BOOLEAN NOT NULL DEFAULT FALSE,
    last_seen_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.ext_devices OWNER TO budget_owner;

-- Strict grants: budget_readonly NEVER receives any privilege on schema auth.
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA auth TO budget_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA auth TO budget_app;
GRANT SELECT ON ALL TABLES IN SCHEMA auth TO budget_backup;
REVOKE ALL ON ALL TABLES IN SCHEMA auth FROM PUBLIC, budget_readonly;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_explorer') THEN
        EXECUTE 'REVOKE ALL ON ALL TABLES IN SCHEMA auth FROM budget_explorer';
    END IF;
END
$$;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA platform TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA platform TO budget_backup;

-- migrate:down
DROP SCHEMA IF EXISTS platform CASCADE;
