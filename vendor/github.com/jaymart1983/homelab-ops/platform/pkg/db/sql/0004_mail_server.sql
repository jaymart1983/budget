-- migrate:up
-- Reusable platform email server tables in schema platform (5-role least-privilege grants).

CREATE TABLE platform.mail_mailboxes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    address TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL DEFAULT '',
    owner_user_id UUID REFERENCES auth.users(id) ON DELETE CASCADE,
    is_shared BOOLEAN NOT NULL DEFAULT FALSE,
    is_catch_all BOOLEAN NOT NULL DEFAULT FALSE,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    signature TEXT NOT NULL DEFAULT '',
    telnyx_inbox_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_mailboxes OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_mailboxes_owner ON platform.mail_mailboxes(owner_user_id);
CREATE INDEX idx_mail_mailboxes_catch_all ON platform.mail_mailboxes(is_catch_all) WHERE is_catch_all = TRUE;
COMMENT ON TABLE platform.mail_mailboxes IS 'Per-user and shared household email addresses managed by pkg/mail.';

CREATE TABLE platform.mail_mailbox_members (
    mailbox_id UUID NOT NULL REFERENCES platform.mail_mailboxes(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    role TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'member')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (mailbox_id, user_id)
);
ALTER TABLE platform.mail_mailbox_members OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_mailbox_members_user ON platform.mail_mailbox_members(user_id);
COMMENT ON TABLE platform.mail_mailbox_members IS 'Membership access table for shared mailboxes.';

CREATE TABLE platform.mail_labels (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    color TEXT NOT NULL DEFAULT '#1d4ed8',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_labels OWNER TO {{SLUG}}_owner;
CREATE UNIQUE INDEX idx_mail_labels_owner_name ON platform.mail_labels(owner_user_id, lower(name));
COMMENT ON TABLE platform.mail_labels IS 'User-defined Gmail-style labels for organizing mail threads.';

CREATE TABLE platform.mail_threads (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    mailbox_id UUID NOT NULL REFERENCES platform.mail_mailboxes(id) ON DELETE CASCADE,
    subject TEXT NOT NULL DEFAULT '(no subject)',
    normalized_subject TEXT NOT NULL DEFAULT '',
    snippet TEXT NOT NULL DEFAULT '',
    participants JSONB NOT NULL DEFAULT '[]'::jsonb,
    message_count INTEGER NOT NULL DEFAULT 0,
    unread_count INTEGER NOT NULL DEFAULT 0,
    is_starred BOOLEAN NOT NULL DEFAULT FALSE,
    is_important BOOLEAN NOT NULL DEFAULT FALSE,
    has_attachments BOOLEAN NOT NULL DEFAULT FALSE,
    folder TEXT NOT NULL DEFAULT 'inbox' CHECK (folder IN ('inbox', 'sent', 'drafts', 'archive', 'spam', 'trash')),
    snoozed_until TIMESTAMPTZ,
    last_message_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_threads OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_threads_mailbox_folder ON platform.mail_threads(mailbox_id, folder, last_message_at DESC);
CREATE INDEX idx_mail_threads_mailbox_starred ON platform.mail_threads(mailbox_id, last_message_at DESC) WHERE is_starred = TRUE;
CREATE INDEX idx_mail_threads_snoozed ON platform.mail_threads(snoozed_until) WHERE snoozed_until IS NOT NULL;
CREATE INDEX idx_mail_threads_norm_subject ON platform.mail_threads(mailbox_id, normalized_subject);
COMMENT ON TABLE platform.mail_threads IS 'Conversation threads grouping related inbound and outbound emails.';

CREATE TABLE platform.mail_thread_labels (
    thread_id UUID NOT NULL REFERENCES platform.mail_threads(id) ON DELETE CASCADE,
    label_id UUID NOT NULL REFERENCES platform.mail_labels(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (thread_id, label_id)
);
ALTER TABLE platform.mail_thread_labels OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_thread_labels_label ON platform.mail_thread_labels(label_id);

CREATE TABLE platform.mail_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id UUID NOT NULL REFERENCES platform.mail_threads(id) ON DELETE CASCADE,
    mailbox_id UUID NOT NULL REFERENCES platform.mail_mailboxes(id) ON DELETE CASCADE,
    direction TEXT NOT NULL CHECK (direction IN ('inbound', 'outbound')),
    rfc_message_id TEXT NOT NULL DEFAULT '',
    in_reply_to TEXT NOT NULL DEFAULT '',
    references_ids TEXT[] NOT NULL DEFAULT '{}',
    telnyx_message_id TEXT NOT NULL DEFAULT '',
    from_address TEXT NOT NULL DEFAULT '',
    from_name TEXT NOT NULL DEFAULT '',
    to_addresses JSONB NOT NULL DEFAULT '[]'::jsonb,
    cc_addresses JSONB NOT NULL DEFAULT '[]'::jsonb,
    bcc_addresses JSONB NOT NULL DEFAULT '[]'::jsonb,
    reply_to TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '(no subject)',
    text_body TEXT NOT NULL DEFAULT '',
    html_body TEXT NOT NULL DEFAULT '',
    sanitized_html TEXT NOT NULL DEFAULT '',
    snippet TEXT NOT NULL DEFAULT '',
    is_read BOOLEAN NOT NULL DEFAULT FALSE,
    is_starred BOOLEAN NOT NULL DEFAULT FALSE,
    is_draft BOOLEAN NOT NULL DEFAULT FALSE,
    delivery_status TEXT NOT NULL DEFAULT 'received' CHECK (delivery_status IN (
        'draft', 'pending_undo', 'scheduled', 'queued', 'sent', 'delivered',
        'deferred', 'bounced', 'failed', 'received', 'cancelled'
    )),
    delivery_error TEXT NOT NULL DEFAULT '',
    scheduled_at TIMESTAMPTZ,
    undo_until TIMESTAMPTZ,
    sent_at TIMESTAMPTZ,
    received_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    search_tsv TSVECTOR GENERATED ALWAYS AS (
        setweight(to_tsvector('english', coalesce(subject, '')), 'A') ||
        setweight(to_tsvector('english', coalesce(from_address, '') || ' ' || coalesce(from_name, '')), 'B') ||
        setweight(to_tsvector('english', coalesce(text_body, '')), 'C')
    ) STORED
);
ALTER TABLE platform.mail_messages OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_messages_thread ON platform.mail_messages(thread_id, created_at ASC);
CREATE INDEX idx_mail_messages_mailbox ON platform.mail_messages(mailbox_id, created_at DESC);
CREATE INDEX idx_mail_messages_rfc_id ON platform.mail_messages(rfc_message_id) WHERE rfc_message_id <> '';
CREATE INDEX idx_mail_messages_telnyx_id ON platform.mail_messages(telnyx_message_id) WHERE telnyx_message_id <> '';
CREATE INDEX idx_mail_messages_pending_undo ON platform.mail_messages(undo_until) WHERE delivery_status = 'pending_undo';
CREATE INDEX idx_mail_messages_scheduled ON platform.mail_messages(scheduled_at) WHERE delivery_status = 'scheduled';
CREATE INDEX idx_mail_messages_search ON platform.mail_messages USING GIN (search_tsv);
COMMENT ON TABLE platform.mail_messages IS 'Individual email messages with RFC 5322 threading metadata, Telnyx status, and full-text index.';

CREATE TABLE platform.mail_attachments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id UUID NOT NULL REFERENCES platform.mail_messages(id) ON DELETE CASCADE,
    media_asset_id TEXT NOT NULL DEFAULT '',
    filename TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT 'application/octet-stream',
    byte_size BIGINT NOT NULL DEFAULT 0,
    content_id TEXT NOT NULL DEFAULT '',
    disposition TEXT NOT NULL DEFAULT 'attachment',
    external_url TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_attachments OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_attachments_message ON platform.mail_attachments(message_id);

CREATE TABLE platform.mail_filter_rules (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    match_from TEXT NOT NULL DEFAULT '',
    match_to TEXT NOT NULL DEFAULT '',
    match_subject TEXT NOT NULL DEFAULT '',
    match_text TEXT NOT NULL DEFAULT '',
    action_label_id UUID REFERENCES platform.mail_labels(id) ON DELETE SET NULL,
    action_archive BOOLEAN NOT NULL DEFAULT FALSE,
    action_star BOOLEAN NOT NULL DEFAULT FALSE,
    action_mark_read BOOLEAN NOT NULL DEFAULT FALSE,
    action_folder TEXT NOT NULL DEFAULT '' CHECK (action_folder IN ('', 'archive', 'spam', 'trash')),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_filter_rules OWNER TO {{SLUG}}_owner;
CREATE INDEX idx_mail_filter_rules_owner ON platform.mail_filter_rules(owner_user_id) WHERE enabled = TRUE;

CREATE TABLE platform.mail_contacts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_user_id UUID NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    contact_count INTEGER NOT NULL DEFAULT 1,
    last_contacted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE platform.mail_contacts OWNER TO {{SLUG}}_owner;
CREATE UNIQUE INDEX idx_mail_contacts_owner_email ON platform.mail_contacts(owner_user_id, lower(email));

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA platform TO {{SLUG}}_app, {{SLUG}}_worker;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA platform TO {{SLUG}}_app, {{SLUG}}_worker;

-- migrate:down
DROP TABLE IF EXISTS platform.mail_contacts;
DROP TABLE IF EXISTS platform.mail_filter_rules;
DROP TABLE IF EXISTS platform.mail_attachments;
DROP TABLE IF EXISTS platform.mail_messages;
DROP TABLE IF EXISTS platform.mail_thread_labels;
DROP TABLE IF EXISTS platform.mail_threads;
DROP TABLE IF EXISTS platform.mail_labels;
DROP TABLE IF EXISTS platform.mail_mailbox_members;
DROP TABLE IF EXISTS platform.mail_mailboxes;
