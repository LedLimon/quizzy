-- +goose Up
-- Group identity and the private delivery address must never be interchangeable.
-- Rights and membership updates may finish out of order on different workers.
ALTER TABLE telegram_unbound_bot
    ADD COLUMN inviter_id bigint CHECK (inviter_id > 0),
    ADD COLUMN membership_time bigint NOT NULL DEFAULT 0,
    ADD COLUMN membership_update bigint NOT NULL DEFAULT 0;
ALTER TABLE telegram_setup_hint
    ADD COLUMN recipient_id bigint CHECK (recipient_id > 0),
    ADD COLUMN group_title text,
    DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS', 'CONNECTED', 'WELCOME', 'START'));

CREATE UNIQUE INDEX telegram_private_welcome ON telegram_setup_hint(welcome_key)
    WHERE welcome_key IS NOT NULL AND recipient_id IS NOT NULL;

-- Old invitations and retries have a group message ID and no trusted recipient.
UPDATE telegram_setup_hint SET welcome_key = NULL, edit_message_id = NULL, retry_blocked = true,
    status = CASE WHEN status = 'PENDING' THEN 'FAILED' ELSE status END
    WHERE welcome_key IS NOT NULL OR status IN ('PENDING','UNKNOWN');

-- +goose Down
DELETE FROM telegram_setup_hint WHERE reason = 'START';
UPDATE telegram_setup_hint SET welcome_key = NULL, edit_message_id = NULL, retry_blocked = true,
    status = CASE WHEN status = 'PENDING' THEN 'FAILED' ELSE status END
    WHERE recipient_id IS NOT NULL;
ALTER TABLE telegram_setup_hint DROP COLUMN recipient_id, DROP COLUMN group_title,
    DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS', 'CONNECTED', 'WELCOME'));
ALTER TABLE telegram_unbound_bot DROP COLUMN inviter_id, DROP COLUMN membership_time, DROP COLUMN membership_update;
