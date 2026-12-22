-- migrate:up
CREATE EXTENSION IF NOT EXISTS pgcrypto;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{{SLUG}}_owner') THEN
        CREATE ROLE {{SLUG}}_owner NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{{SLUG}}_app') THEN
        CREATE ROLE {{SLUG}}_app NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{{SLUG}}_worker') THEN
        CREATE ROLE {{SLUG}}_worker NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{{SLUG}}_explorer') THEN
        CREATE ROLE {{SLUG}}_explorer NOLOGIN;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '{{SLUG}}_readonly') THEN
        CREATE ROLE {{SLUG}}_readonly NOLOGIN;
    END IF;
END
$$;

CREATE SCHEMA IF NOT EXISTS auth AUTHORIZATION {{SLUG}}_owner;
CREATE SCHEMA IF NOT EXISTS platform AUTHORIZATION {{SLUG}}_owner;
CREATE SCHEMA IF NOT EXISTS core AUTHORIZATION {{SLUG}}_owner;

REVOKE ALL ON SCHEMA auth FROM PUBLIC, {{SLUG}}_explorer, {{SLUG}}_readonly;
GRANT USAGE ON SCHEMA auth TO {{SLUG}}_app;

REVOKE ALL ON SCHEMA platform FROM PUBLIC;
GRANT USAGE ON SCHEMA platform TO {{SLUG}}_app, {{SLUG}}_worker;

REVOKE ALL ON SCHEMA core FROM PUBLIC;
GRANT USAGE ON SCHEMA core TO {{SLUG}}_app, {{SLUG}}_worker, {{SLUG}}_explorer, {{SLUG}}_readonly;

-- migrate:down
DROP SCHEMA IF EXISTS core;
DROP SCHEMA IF EXISTS platform;
DROP SCHEMA IF EXISTS auth;
