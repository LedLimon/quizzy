-- +goose Up
-- A welcome has no team yet. Keep its button bound to the confirmed
-- delivery until setup consumes it or the bot leaves the chat.
ALTER TABLE telegram_setup_hint DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS', 'CONNECTED', 'WELCOME')),
    ADD COLUMN welcome_key uuid CHECK (welcome_key IS NULL OR reason = 'WELCOME'),
    ADD COLUMN edit_message_id bigint CHECK (edit_message_id IS NULL OR
        (reason = 'CONNECTED' AND edit_message_id > 0));

CREATE UNIQUE INDEX telegram_current_welcome ON telegram_setup_hint(chat_id)
    WHERE welcome_key IS NOT NULL AND status <> 'FAILED';
CREATE INDEX telegram_setup_edit_retry ON telegram_setup_hint(updated_at)
    WHERE status = 'UNKNOWN' AND edit_message_id IS NOT NULL;
CREATE INDEX telegram_inbox_bot_transitions ON telegram_inbox(update_id)
    WHERE kind = 'bot' AND status <> 'DONE' AND payload->>'ResetWelcome' = 'true';

-- +goose Down
DROP INDEX telegram_inbox_bot_transitions;
DROP INDEX telegram_setup_edit_retry;
DROP INDEX telegram_current_welcome;
DELETE FROM telegram_setup_hint WHERE reason = 'WELCOME';
ALTER TABLE telegram_setup_hint DROP COLUMN edit_message_id, DROP COLUMN welcome_key,
    DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS', 'CONNECTED'));
