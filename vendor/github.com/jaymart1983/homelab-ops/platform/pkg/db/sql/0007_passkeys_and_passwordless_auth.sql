-- migrate:up
-- Additive WebAuthn discoverable passkeys, passwordless Email/SMS/Invite OTP, and TOTP MFA tables in schema auth.
-- Strict 5-role isolation: OWNER TO {{SLUG}}_owner, CRUD to {{SLUG}}_app only, ZERO grants to {{SLUG}}_readonly, {{SLUG}}_explorer, or {{SLUG}}_worker.

CREATE TABLE IF NOT EXISTS auth.webauthn_credentials (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    credential_id BYTEA NOT NULL UNIQUE,
    public_key BYTEA NOT NULL,
    attestation_type TEXT NOT NULL DEFAULT 'none',
    aaguid BYTEA NOT NULL DEFAULT ''::bytea,
    sign_count BIGINT NOT NULL DEFAULT 0,
    transports TEXT[] NOT NULL DEFAULT '{}'::text[],
    backup_eligible BOOLEAN NOT NULL DEFAULT FALSE,
    backup_state BOOLEAN NOT NULL DEFAULT FALSE,
    label TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ
);
ALTER TABLE auth.webauthn_credentials OWNER TO {{SLUG}}_owner;

CREATE INDEX IF NOT EXISTS idx_auth_webauthn_credentials_user_id
    ON auth.webauthn_credentials (user_id, created_at DESC);

COMMENT ON TABLE auth.webauthn_credentials IS 'Discoverable FIDO2/WebAuthn passkey credentials registered by authenticated users.';
COMMENT ON COLUMN auth.webauthn_credentials.id IS 'Primary UUID identifier for the registered passkey.';
COMMENT ON COLUMN auth.webauthn_credentials.user_id IS 'Owning user in auth.users.';
COMMENT ON COLUMN auth.webauthn_credentials.credential_id IS 'Raw WebAuthn credential ID bytes returned by the authenticator.';
COMMENT ON COLUMN auth.webauthn_credentials.public_key IS 'COSE-encoded credential public key bytes.';
COMMENT ON COLUMN auth.webauthn_credentials.attestation_type IS 'WebAuthn attestation type reported during registration (e.g. none, basic_full).';
COMMENT ON COLUMN auth.webauthn_credentials.aaguid IS '16-byte Authenticator Attestation GUID (AAGUID) identifying the authenticator model.';
COMMENT ON COLUMN auth.webauthn_credentials.sign_count IS 'Last verified monotonic authenticator signature counter.';
COMMENT ON COLUMN auth.webauthn_credentials.transports IS 'Authenticator transport hints (e.g. internal, hybrid, usb, nfc, ble).';
COMMENT ON COLUMN auth.webauthn_credentials.backup_eligible IS 'WebAuthn BE flag indicating whether the passkey is eligible for cloud backup/sync.';
COMMENT ON COLUMN auth.webauthn_credentials.backup_state IS 'WebAuthn BS flag indicating whether the passkey is currently backed up/synced.';
COMMENT ON COLUMN auth.webauthn_credentials.label IS 'User-provided friendly label for the passkey (e.g. MacBook Touch ID).';
COMMENT ON COLUMN auth.webauthn_credentials.created_at IS 'Timestamp when the passkey was registered.';
COMMENT ON COLUMN auth.webauthn_credentials.last_used_at IS 'Timestamp when the passkey was most recently used to sign in.';

REVOKE ALL ON auth.webauthn_credentials FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.webauthn_credentials TO {{SLUG}}_app;

CREATE TABLE IF NOT EXISTS auth.webauthn_challenges (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    challenge TEXT NOT NULL UNIQUE,
    purpose TEXT NOT NULL CHECK (purpose IN ('register', 'login')),
    user_id UUID REFERENCES auth.users(id) ON DELETE CASCADE,
    session_data JSONB NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ
);
ALTER TABLE auth.webauthn_challenges OWNER TO {{SLUG}}_owner;

CREATE INDEX IF NOT EXISTS idx_auth_webauthn_challenges_expires_at
    ON auth.webauthn_challenges (expires_at);

COMMENT ON TABLE auth.webauthn_challenges IS 'Single-use short-lived WebAuthn registration and discoverable login ceremony challenges.';
COMMENT ON COLUMN auth.webauthn_challenges.id IS 'Primary UUID identifier returned to the browser as challenge_id.';
COMMENT ON COLUMN auth.webauthn_challenges.challenge IS 'Base64url-encoded WebAuthn challenge string.';
COMMENT ON COLUMN auth.webauthn_challenges.purpose IS 'Ceremony purpose: register (authenticated passkey enrollment) or login (discoverable sign-in).';
COMMENT ON COLUMN auth.webauthn_challenges.user_id IS 'Owning user ID for registration ceremonies; NULL for discoverable login ceremonies.';
COMMENT ON COLUMN auth.webauthn_challenges.session_data IS 'Serialized go-webauthn SessionData JSON required to validate the ceremony response.';
COMMENT ON COLUMN auth.webauthn_challenges.expires_at IS 'Expiration timestamp after which the challenge can no longer be consumed.';
COMMENT ON COLUMN auth.webauthn_challenges.consumed_at IS 'Timestamp when the challenge was atomically consumed (single-use enforcement).';

REVOKE ALL ON auth.webauthn_challenges FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.webauthn_challenges TO {{SLUG}}_app;

CREATE TABLE IF NOT EXISTS auth.otp_challenges (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    channel TEXT NOT NULL CHECK (channel IN ('email', 'sms', 'invite')),
    target TEXT NOT NULL,
    user_id UUID REFERENCES auth.users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    link_token_hash TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    attempts INT NOT NULL DEFAULT 0,
    consumed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE auth.otp_challenges OWNER TO {{SLUG}}_owner;

CREATE INDEX IF NOT EXISTS idx_auth_otp_challenges_channel_target
    ON auth.otp_challenges (channel, lower(target), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_auth_otp_challenges_link_token_hash
    ON auth.otp_challenges (link_token_hash)
    WHERE link_token_hash <> '';

COMMENT ON TABLE auth.otp_challenges IS 'Single-use HMAC-hashed passwordless OTP codes and magic links for email, SMS, and admin invite sign-in.';
COMMENT ON COLUMN auth.otp_challenges.id IS 'Primary UUID identifier for the OTP challenge.';
COMMENT ON COLUMN auth.otp_challenges.channel IS 'Delivery channel: email, sms, or invite.';
COMMENT ON COLUMN auth.otp_challenges.target IS 'Normalized destination email address or E.164 phone number.';
COMMENT ON COLUMN auth.otp_challenges.user_id IS 'Optional target user ID in auth.users when known at issuance time.';
COMMENT ON COLUMN auth.otp_challenges.code_hash IS 'HMAC-SHA256 hash of the 6-digit one-time verification code.';
COMMENT ON COLUMN auth.otp_challenges.link_token_hash IS 'Optional HMAC-SHA256 hash of a one-click magic link or invite token.';
COMMENT ON COLUMN auth.otp_challenges.expires_at IS 'Expiration timestamp after which the OTP challenge is rejected.';
COMMENT ON COLUMN auth.otp_challenges.attempts IS 'Failed verification attempts counter for lockout enforcement.';
COMMENT ON COLUMN auth.otp_challenges.consumed_at IS 'Timestamp when the OTP challenge was atomically consumed.';
COMMENT ON COLUMN auth.otp_challenges.created_at IS 'Timestamp when the OTP challenge was issued.';

REVOKE ALL ON auth.otp_challenges FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.otp_challenges TO {{SLUG}}_app;

CREATE TABLE IF NOT EXISTS auth.totp_factors (
    user_id UUID PRIMARY KEY REFERENCES auth.users(id) ON DELETE CASCADE,
    secret_encrypted TEXT NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    verified_at TIMESTAMPTZ,
    last_used_step BIGINT NOT NULL DEFAULT -1
);
ALTER TABLE auth.totp_factors OWNER TO {{SLUG}}_owner;

COMMENT ON TABLE auth.totp_factors IS 'Encrypted RFC 6238 TOTP authenticator app secrets for optional per-user MFA.';
COMMENT ON COLUMN auth.totp_factors.user_id IS 'User ID in auth.users owning this TOTP factor.';
COMMENT ON COLUMN auth.totp_factors.secret_encrypted IS 'AES-256-GCM encrypted TOTP shared secret derived from APP_SESSION_KEY.';
COMMENT ON COLUMN auth.totp_factors.enabled IS 'Whether TOTP MFA is verified and active for this user.';
COMMENT ON COLUMN auth.totp_factors.created_at IS 'Timestamp when TOTP enrollment was initiated.';
COMMENT ON COLUMN auth.totp_factors.verified_at IS 'Timestamp when the user verified their first TOTP code.';
COMMENT ON COLUMN auth.totp_factors.last_used_step IS 'Most recently accepted 30-second TOTP time step to prevent single-window replay.';

REVOKE ALL ON auth.totp_factors FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.totp_factors TO {{SLUG}}_app;

CREATE TABLE IF NOT EXISTS auth.totp_recovery_codes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at TIMESTAMPTZ
);
ALTER TABLE auth.totp_recovery_codes OWNER TO {{SLUG}}_owner;

CREATE INDEX IF NOT EXISTS idx_auth_totp_recovery_codes_user_id
    ON auth.totp_recovery_codes (user_id)
    WHERE used_at IS NULL;

COMMENT ON TABLE auth.totp_recovery_codes IS 'Single-use HMAC-hashed recovery codes for users with TOTP MFA enabled.';
COMMENT ON COLUMN auth.totp_recovery_codes.id IS 'Primary UUID identifier for the recovery code record.';
COMMENT ON COLUMN auth.totp_recovery_codes.user_id IS 'User ID in auth.users owning this recovery code.';
COMMENT ON COLUMN auth.totp_recovery_codes.code_hash IS 'HMAC-SHA256 hash of the recovery code.';
COMMENT ON COLUMN auth.totp_recovery_codes.used_at IS 'Timestamp when the recovery code was consumed (NULL while unused).';

REVOKE ALL ON auth.totp_recovery_codes FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE, DELETE ON auth.totp_recovery_codes TO {{SLUG}}_app;

-- migrate:down
DROP TABLE IF EXISTS auth.totp_recovery_codes;
DROP TABLE IF EXISTS auth.totp_factors;
DROP TABLE IF EXISTS auth.otp_challenges;
DROP TABLE IF EXISTS auth.webauthn_challenges;
DROP TABLE IF EXISTS auth.webauthn_credentials;
