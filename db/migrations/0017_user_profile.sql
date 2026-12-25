-- migrate:up
-- Additive toggleable user profile JSONB column and standardized avatar storage on auth.users
-- (homelab-ops/platform v0.9.1). Schema auth revokes all privileges from budget_readonly and budget_explorer.
ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS profile JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS avatar_data BYTEA;
ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS avatar_mime TEXT NOT NULL DEFAULT '';
ALTER TABLE auth.users
    ADD COLUMN IF NOT EXISTS avatar_updated_at TIMESTAMPTZ;

COMMENT ON COLUMN auth.users.profile IS 'Optional per-app user profile fields (phone, address, about_me, timezone).';
COMMENT ON COLUMN auth.users.avatar_data IS 'Optional custom uploaded user avatar bytes (max 1 MiB, image/webp|jpeg|png).';
COMMENT ON COLUMN auth.users.avatar_mime IS 'Verified magic-byte MIME type for avatar_data.';
COMMENT ON COLUMN auth.users.avatar_updated_at IS 'Timestamp of the last custom avatar update (used for cache-busting ?v=).';

-- migrate:down
ALTER TABLE auth.users
    DROP COLUMN IF EXISTS avatar_updated_at,
    DROP COLUMN IF EXISTS avatar_mime,
    DROP COLUMN IF EXISTS avatar_data,
    DROP COLUMN IF EXISTS profile;
