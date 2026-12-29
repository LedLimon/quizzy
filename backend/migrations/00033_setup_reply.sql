-- +goose Up
-- Successful replies share the durable send and retry protocol used by
-- rejections. Never persist an application URL or a Telegram profile here.
ALTER TABLE telegram_setup_hint DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS', 'CONNECTED'));

-- Retire only the old, untouched first /setup job. A positive revision
-- would cause startup reconciliation to recreate the empty post.
WITH unused AS (
    DELETE FROM delivery_job j USING team t
    WHERE j.team_id = t.id AND t.schedule_revision = 1
      AND j.kind = 'REFRESH_PIN' AND j.dedupe_key = 'setup:' || t.id
      AND j.payload = '{"revision":1,"reason":"setup"}' AND j.game_id IS NULL
      AND j.status = 'PENDING' AND j.attempts = 0 AND j.message_id IS NULL AND j.pin_absent_at IS NULL
      AND NOT EXISTS (SELECT FROM delivery_attempt WHERE job_id = j.id)
      AND NOT EXISTS (SELECT FROM delivery_job other WHERE other.team_id = t.id AND other.id <> j.id)
    RETURNING j.team_id
)
UPDATE team SET schedule_revision = 0 FROM unused WHERE id = unused.team_id;

-- A team without a schedule has nothing to repair if the bot loses access.
CREATE OR REPLACE TRIGGER pin_access_lost BEFORE UPDATE OF bot_can_deliver ON team
    FOR EACH ROW WHEN (OLD.bot_can_deliver AND NOT NEW.bot_can_deliver AND NEW.status = 'ACTIVE'
        AND NEW.schedule_revision > 0)
    EXECUTE FUNCTION request_pin_repair();

-- +goose Down
CREATE OR REPLACE TRIGGER pin_access_lost BEFORE UPDATE OF bot_can_deliver ON team
    FOR EACH ROW WHEN (OLD.bot_can_deliver AND NOT NEW.bot_can_deliver AND NEW.status = 'ACTIVE')
    EXECUTE FUNCTION request_pin_repair();

UPDATE telegram_setup_hint SET reason = 'ADMIN_EXISTS' WHERE reason = 'CONNECTED';
ALTER TABLE telegram_setup_hint DROP CONSTRAINT telegram_setup_hint_reason_check,
    ADD CONSTRAINT telegram_setup_hint_reason_check
        CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS'));
