-- +goose Up
-- One outstanding snapshot per team. Reconnecting replaces the request,
-- so an earlier worker can neither write another page nor clear its successor.
CREATE TABLE telegram_participant_import (
    team_id uuid PRIMARY KEY REFERENCES team(id) ON DELETE CASCADE,
    request_id uuid NOT NULL DEFAULT gen_random_uuid(),
    bot_id bigint NOT NULL,
    chat_id bigint NOT NULL,
    origin bigint NOT NULL,
    run_at timestamptz NOT NULL DEFAULT now()
);

-- One MTProto session per bot. Keep Telegram's cooldown across restarts.
CREATE TABLE telegram_participant_limit (
    bot_id bigint PRIMARY KEY,
    request_id uuid NOT NULL,
    retry_at timestamptz NOT NULL
);

-- A leave can precede both the first page and the migration message.
-- Key by Telegram chat so discarding a temporary setup keeps the cursor.
CREATE TABLE telegram_member_departure (
    chat_id bigint NOT NULL,
    telegram_user_id bigint NOT NULL,
    event_time bigint NOT NULL,
    update_id bigint NOT NULL,
    PRIMARY KEY (chat_id, telegram_user_id)
);

CREATE INDEX telegram_inbox_membership ON telegram_inbox ((payload->>'ChatID'))
    WHERE kind IN ('join','depart') AND status <> 'DONE';

ALTER TABLE team_member ADD COLUMN discovered boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE team_member DROP COLUMN discovered;
DROP INDEX telegram_inbox_membership;
DROP TABLE telegram_member_departure;
DROP TABLE telegram_participant_limit;
DROP TABLE telegram_participant_import;
