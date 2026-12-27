-- migrate:up
-- Additive opt-in email verification (link + 6-digit code) and PBKDF2 password auth in schema auth.
-- Zero grants to {{SLUG}}_readonly, {{SLUG}}_explorer, or {{SLUG}}_worker roles.

ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS password_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;

COMMENT ON COLUMN auth.users.password_hash IS 'PBKDF2-SHA256 (600000 iterations) salted password hash when opt-in password auth is used.';
COMMENT ON COLUMN auth.users.email_verified_at IS 'Timestamp when the user proved ownership of their email address via verification link/code or verified OIDC.';

CREATE TABLE IF NOT EXISTS auth.email_verification_tokens (
    token_hash TEXT PRIMARY KEY,
    code_hash TEXT NOT NULL,
    email TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    purpose TEXT NOT NULL CHECK (purpose IN ('register', 'reset')),
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    attempts INT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
ALTER TABLE auth.email_verification_tokens OWNER TO {{SLUG}}_owner;

CREATE INDEX IF NOT EXISTS idx_auth_email_verification_email_purpose
    ON auth.email_verification_tokens (lower(email), purpose, created_at DESC);

COMMENT ON TABLE auth.email_verification_tokens IS 'Single-use HMAC-hashed email verification links and 6-digit codes for opt-in password registration and password reset (15m TTL, max 5 attempts).';
COMMENT ON COLUMN auth.email_verification_tokens.token_hash IS 'HMAC-SHA256 hash of the CSPRNG URL verification token.';
COMMENT ON COLUMN auth.email_verification_tokens.code_hash IS 'HMAC-SHA256 hash of the 6-digit verification code.';
COMMENT ON COLUMN auth.email_verification_tokens.purpose IS 'Token purpose: register (new password account) or reset (password recovery).';
COMMENT ON COLUMN auth.email_verification_tokens.attempts IS 'Failed verification attempts counter (locked out at 5 attempts).';

REVOKE ALL ON auth.email_verification_tokens FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.email_verification_tokens TO {{SLUG}}_app;

-- migrate:down
DROP TABLE IF EXISTS auth.email_verification_tokens;
ALTER TABLE auth.users
    DROP COLUMN IF EXISTS email_verified_at,
    DROP COLUMN IF EXISTS password_hash;
