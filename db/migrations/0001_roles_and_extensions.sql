-- migrate:up
-- Bootstrap the 5 least-privilege roles and required extensions.
-- Run as the PostgreSQL superuser once when initializing a fresh database (see docs/SETUP.md).

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_owner') THEN
        CREATE ROLE budget_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_app') THEN
        CREATE ROLE budget_app NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_worker') THEN
        CREATE ROLE budget_worker NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_readonly') THEN
        CREATE ROLE budget_readonly NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'budget_backup') THEN
        CREATE ROLE budget_backup NOLOGIN;
    END IF;
END
$$;

CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE SCHEMA IF NOT EXISTS auth AUTHORIZATION budget_owner;
CREATE SCHEMA IF NOT EXISTS fin AUTHORIZATION budget_owner;
CREATE SCHEMA IF NOT EXISTS ops AUTHORIZATION budget_owner;

REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO budget_owner;
GRANT USAGE ON SCHEMA public TO budget_app, budget_worker, budget_readonly;

-- Strict role boundaries: budget_readonly NEVER gets access to schema auth.
GRANT USAGE, CREATE ON SCHEMA auth TO budget_owner;
GRANT USAGE ON SCHEMA auth TO budget_app, budget_worker, budget_backup;

GRANT USAGE, CREATE ON SCHEMA fin TO budget_owner;
GRANT USAGE ON SCHEMA fin TO budget_app, budget_worker, budget_readonly, budget_backup;

GRANT USAGE, CREATE ON SCHEMA ops TO budget_owner;
GRANT USAGE ON SCHEMA ops TO budget_app, budget_worker, budget_readonly, budget_backup;

-- migrate:down
-- Roles and schemas are not dropped automatically in down migration to prevent accidental data loss.
SELECT 1;
