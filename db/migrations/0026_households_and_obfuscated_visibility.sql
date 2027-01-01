-- migrate:up
-- Independent Users + Configurable Households (with email invites & owner transfer)
-- + 3-Tier Account Visibility ('full' | 'obfuscated' | 'balance_only'; removes 'private')
-- ZERO data loss: auto-bootstraps a default Household for existing primary admin/owner
-- and links existing accounts cleanly.

CREATE TABLE IF NOT EXISTS fin.households (
    id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL DEFAULT 'Household',
    owner_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_fin_households_owner ON fin.households(owner_user_id);

CREATE TABLE IF NOT EXISTS fin.household_members (
    id BIGSERIAL PRIMARY KEY,
    household_id BIGINT NOT NULL REFERENCES fin.households(id) ON DELETE CASCADE,
    user_id UUID REFERENCES auth.users(id) ON DELETE CASCADE,
    invited_email TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'member'
        CHECK (role IN ('owner', 'member')),
    status TEXT NOT NULL DEFAULT 'invited'
        CHECK (status IN ('invited', 'active', 'declined')),
    invited_by_user_id UUID REFERENCES auth.users(id) ON DELETE SET NULL,
    joined_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_fin_household_members_hh_email
    ON fin.household_members(household_id, LOWER(invited_email));
CREATE INDEX IF NOT EXISTS idx_fin_household_members_user_status
    ON fin.household_members(user_id, status);
CREATE INDEX IF NOT EXISTS idx_fin_household_members_email_status
    ON fin.household_members(LOWER(invited_email), status);

COMMENT ON TABLE fin.households IS 'Configurable household groups. Signed-in users start independent and may create a household or join via email invite.';
COMMENT ON TABLE fin.household_members IS 'Active and invited household memberships. Owner defaults to creator and can be reassigned once 2+ active members exist.';

-- Add household_id to accounts & migrate visibility enum ('full', 'obfuscated', 'balance_only')
ALTER TABLE fin.accounts
    ADD COLUMN IF NOT EXISTS household_id BIGINT REFERENCES fin.households(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_fin_accounts_household_id
    ON fin.accounts(household_id);

-- Migrate any legacy 'private' visibility rows to 'balance_only' (no data loss)
UPDATE fin.accounts
SET visibility = 'balance_only'
WHERE visibility = 'private';

-- Replace old visibility CHECK constraint with 3-tier ('full', 'obfuscated', 'balance_only')
DO $$
DECLARE
    con_name TEXT;
BEGIN
    FOR con_name IN
        SELECT c.conname
        FROM pg_constraint c
        JOIN pg_class t ON t.oid = c.conrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = 'fin'
          AND t.relname = 'accounts'
          AND c.contype = 'c'
          AND pg_get_constraintdef(c.oid) ILIKE '%visibility%'
    LOOP
        EXECUTE format('ALTER TABLE fin.accounts DROP CONSTRAINT %I', con_name);
    END LOOP;
END $$;

ALTER TABLE fin.accounts
    ADD CONSTRAINT accounts_visibility_check
    CHECK (visibility IN ('full', 'obfuscated', 'balance_only'));

COMMENT ON COLUMN fin.accounts.visibility IS 'Per-user household visibility mode: full (all household members see balance + full txs), obfuscated (non-owners see balance + exact amount/date/running_balance/category with merchant/description/notes redacted server-side), balance_only (non-owners see balance only, zero txs).';
COMMENT ON COLUMN fin.accounts.household_id IS 'Optional household this account belongs to. NULL means independent user account visible only to owner_user_id.';

-- ZERO Data Loss Auto-Bootstrap: create a default Household owned by the existing primary admin/user
-- and link existing accounts so nothing disappears on upgrade.
DO $$
DECLARE
    v_owner_id UUID;
    v_owner_email TEXT;
    v_hh_id BIGINT;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM fin.households) THEN
        SELECT id, email
        INTO v_owner_id, v_owner_email
        FROM auth.users
        ORDER BY (CASE WHEN role = 'admin' THEN 0 ELSE 1 END), created_at ASC
        LIMIT 1;

        IF v_owner_id IS NOT NULL OR EXISTS (SELECT 1 FROM fin.accounts) THEN
            INSERT INTO fin.households (name, owner_user_id)
            VALUES ('Household', v_owner_id)
            RETURNING id INTO v_hh_id;

            IF v_owner_id IS NOT NULL THEN
                INSERT INTO fin.household_members (
                    household_id, user_id, invited_email, role, status, invited_by_user_id, joined_at
                )
                VALUES (
                    v_hh_id, v_owner_id, LOWER(COALESCE(v_owner_email, '')), 'owner', 'active', v_owner_id, NOW()
                )
                ON CONFLICT DO NOTHING;
            END IF;

            UPDATE fin.accounts
            SET household_id = v_hh_id,
                owner_user_id = COALESCE(owner_user_id, v_owner_id)
            WHERE household_id IS NULL;
        END IF;
    END IF;
END $$;

-- Strict 5-role least-privilege grants on fin schema (zero auth grants)
ALTER TABLE fin.households OWNER TO budget_owner;
ALTER TABLE fin.household_members OWNER TO budget_owner;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA fin TO budget_app, budget_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA fin TO budget_app, budget_worker;
GRANT SELECT ON ALL TABLES IN SCHEMA fin TO budget_readonly, budget_backup;

-- migrate:down
DROP INDEX IF EXISTS idx_fin_accounts_household_id;
ALTER TABLE fin.accounts
    DROP CONSTRAINT IF EXISTS accounts_visibility_check;
ALTER TABLE fin.accounts
    ADD CONSTRAINT accounts_visibility_check
    CHECK (visibility IN ('full', 'balance_only', 'private'));
ALTER TABLE fin.accounts
    DROP COLUMN IF EXISTS household_id;
DROP TABLE IF EXISTS fin.household_members CASCADE;
DROP TABLE IF EXISTS fin.households CASCADE;
