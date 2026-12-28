-- +goose Up
-- A team may move while a request is in flight. Its current chat is not
-- evidence of where an earlier attempt (or operator check) took place.
CREATE TABLE delivery_attempt (
    job_id uuid NOT NULL REFERENCES delivery_job(id) ON DELETE CASCADE,
    attempt integer NOT NULL CHECK (attempt >= 0),
    chat_id bigint,
    retry_at timestamptz,
    checked_at timestamptz,
    checked_chat_id bigint,
    checked_message_id bigint CHECK (checked_message_id > 0),
    PRIMARY KEY (job_id, attempt),
    CHECK (checked_message_id IS NULL OR checked_chat_id IS NOT NULL),
    CHECK (checked_chat_id IS NULL OR checked_at IS NOT NULL)
);

-- Leave historical destinations unknown. Retain the old absence boundary
-- and any remaining 429 delay even for superseded jobs.
INSERT INTO delivery_attempt(job_id, attempt, checked_at, retry_at)
SELECT id, attempts, pin_absent_at,
    CASE WHEN last_error = 'delivery rate limited' THEN run_at END
FROM delivery_job
WHERE attempts > 0 OR status IN ('SENT', 'UNKNOWN', 'SENDING') OR pin_absent_at IS NOT NULL;

CREATE INDEX ix_delivery_chat_retry ON delivery_attempt(chat_id, retry_at)
    WHERE retry_at IS NOT NULL;

-- Setup hints and deliveries use the same Telegram chat quota. A future
-- hint run_at is only set for a definite 429, even if later cancelled.
CREATE INDEX telegram_hint_chat_retry ON telegram_setup_hint(chat_id,run_at);
CREATE VIEW telegram_paused_chat AS
    SELECT chat_id FROM telegram_setup_hint WHERE run_at > now()
    UNION ALL
    SELECT chat_id FROM delivery_attempt WHERE retry_at > now() AND chat_id IS NOT NULL
    UNION ALL
    SELECT t.chat_id FROM delivery_attempt a
    JOIN delivery_job j ON j.id=a.job_id JOIN team t ON t.id=j.team_id
    WHERE a.chat_id IS NULL AND a.retry_at > now();

-- +goose Down
DROP VIEW telegram_paused_chat;
DROP INDEX telegram_hint_chat_retry;
DROP TABLE delivery_attempt;
