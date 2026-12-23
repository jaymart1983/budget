-- migrate:up
-- Optional platform capability tables (AI threads, notifications, media, browser extension, jobs).

CREATE TABLE platform.ai_threads (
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
ALTER TABLE platform.ai_threads OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_ai_threads_owner ON platform.ai_threads(owner_user_id, updated_at DESC);

CREATE TABLE platform.ai_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id UUID NOT NULL REFERENCES platform.ai_threads(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('user', 'assistant', 'tool', 'system')),
    content TEXT NOT NULL DEFAULT '',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.ai_messages OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_ai_messages_thread ON platform.ai_messages(thread_id, created_at ASC);

CREATE TABLE platform.ai_approvals (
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
ALTER TABLE platform.ai_approvals OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.notifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    link_url TEXT NOT NULL DEFAULT '',
    level TEXT NOT NULL DEFAULT 'info' CHECK (level IN ('info', 'ok', 'warn', 'danger')),
    read_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.notifications OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.push_subscriptions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth_secret TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.push_subscriptions OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.media_assets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    storage_key TEXT NOT NULL UNIQUE,
    content_type TEXT NOT NULL,
    byte_size BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.media_assets OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.ext_devices (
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
ALTER TABLE platform.ext_devices OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.chat_rooms (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    title TEXT NOT NULL DEFAULT 'Conversation',
    entity_type TEXT NOT NULL DEFAULT '',
    entity_id TEXT NOT NULL DEFAULT '',
    participant_ids TEXT[] NOT NULL DEFAULT '{}',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.chat_rooms OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.chat_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id UUID NOT NULL REFERENCES platform.chat_rooms(id) ON DELETE CASCADE,
    sender_user_id TEXT NOT NULL,
    sender_name TEXT NOT NULL DEFAULT '',
    sender_role TEXT NOT NULL DEFAULT '',
    channel TEXT NOT NULL DEFAULT 'app' CHECK (channel IN ('app', 'sms', 'email', 'whatsapp', 'signal')),
    body TEXT NOT NULL DEFAULT '',
    media_asset_ids TEXT[] NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'sent' CHECK (status IN ('sent', 'draft', 'discarded')),
    ai_generated BOOLEAN NOT NULL DEFAULT FALSE,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.chat_messages OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_chat_messages_room ON platform.chat_messages(room_id, created_at ASC);

CREATE TABLE platform.comms_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    direction TEXT NOT NULL CHECK (direction IN ('outbound', 'inbound')),
    channel TEXT NOT NULL CHECK (channel IN ('sms', 'email', 'whatsapp', 'signal')),
    provider TEXT NOT NULL DEFAULT 'log',
    peer TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',
    external_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'sent' CHECK (status IN ('sent', 'received', 'failed')),
    error_detail TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.comms_messages OWNER TO {{SLUG}}_owner;

CREATE TABLE platform.rtc_calls (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    caller_id TEXT NOT NULL,
    caller_name TEXT NOT NULL DEFAULT '',
    callee_id TEXT NOT NULL,
    callee_name TEXT NOT NULL DEFAULT '',
    context TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'ringing' CHECK (status IN ('ringing', 'active', 'ended', 'declined', 'missed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at TIMESTAMPTZ,
    ended_at TIMESTAMPTZ
);
ALTER TABLE platform.rtc_calls OWNER TO {{SLUG}}_owner;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA platform TO {{SLUG}}_app, {{SLUG}}_worker;

-- migrate:down
DROP TABLE IF EXISTS platform.rtc_calls;
DROP TABLE IF EXISTS platform.comms_messages;
DROP TABLE IF EXISTS platform.chat_messages;
DROP TABLE IF EXISTS platform.chat_rooms;
DROP TABLE IF EXISTS platform.ext_devices;
DROP TABLE IF EXISTS platform.media_assets;
DROP TABLE IF EXISTS platform.push_subscriptions;
DROP TABLE IF EXISTS platform.notifications;
DROP TABLE IF EXISTS platform.ai_approvals;
DROP TABLE IF EXISTS platform.ai_messages;
DROP TABLE IF EXISTS platform.ai_threads;
