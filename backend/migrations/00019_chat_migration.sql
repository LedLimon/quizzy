-- +goose Up
-- An uncompleted migration reserves both chat IDs, including while another
-- worker owns the lease. DONE rows have already discarded their payload.
CREATE INDEX telegram_inbox_migrations ON telegram_inbox (update_id)
    WHERE kind = 'migrate' AND status <> 'DONE';
CREATE VIEW telegram_pending_migration AS
    SELECT (payload->>'ChatID')::bigint AS old_chat_id,
           (payload->>'NewChatID')::bigint AS new_chat_id
    FROM telegram_inbox WHERE kind = 'migrate' AND status <> 'DONE';

-- A member update from the new group can arrive before either migration
-- message. Keep only the last transition of an existing Quizzy user.
CREATE TABLE telegram_unbound_event (
    chat_id bigint NOT NULL,
    user_id uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    event_time bigint NOT NULL,
    update_id bigint NOT NULL,
    joined boolean NOT NULL,
    PRIMARY KEY (chat_id, user_id)
);

CREATE TABLE telegram_unbound_bot (
    chat_id bigint PRIMARY KEY,
    event_time bigint NOT NULL,
    update_id bigint NOT NULL,
    can_deliver boolean NOT NULL,
    can_send boolean NOT NULL
);

-- Keep disputed aliases separate from confirmed moves. Neither endpoint
-- may be reused by /setup, even if it has no team yet.
CREATE TABLE telegram_chat_conflict (
    old_chat_id bigint NOT NULL,
    new_chat_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (old_chat_id, new_chat_id)
);

-- A paused pin alone is not evidence that the bot can still post text.
ALTER TABLE team ADD COLUMN bot_can_send boolean NOT NULL DEFAULT true;
UPDATE team SET bot_can_send = false WHERE NOT bot_can_deliver OR status <> 'ACTIVE';

-- A revocation can race the reply to a send before a team exists.
ALTER TABLE telegram_setup_hint ADD COLUMN retry_blocked boolean NOT NULL DEFAULT false;
CREATE INDEX telegram_setup_hint_revocable ON telegram_setup_hint (chat_id)
    WHERE status IN ('PENDING','UNKNOWN') AND NOT retry_blocked;

-- +goose Down
DROP INDEX telegram_setup_hint_revocable;
ALTER TABLE telegram_setup_hint DROP COLUMN retry_blocked;
ALTER TABLE team DROP COLUMN bot_can_send;
DROP TABLE telegram_chat_conflict;
DROP TABLE telegram_unbound_bot;
DROP TABLE telegram_unbound_event;
DROP VIEW telegram_pending_migration;
DROP INDEX telegram_inbox_migrations;
