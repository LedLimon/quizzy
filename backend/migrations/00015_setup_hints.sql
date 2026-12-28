-- +goose Up
-- A rejected /setup often has no team. Commit the reason alongside inbox
-- completion so that a retry never reinterprets the command as a new grant.
CREATE TABLE telegram_setup_hint (
    update_id bigint PRIMARY KEY REFERENCES telegram_inbox(update_id),
    chat_id bigint NOT NULL,
    reason text NOT NULL CHECK (reason IN ('ROLE_REQUIRED', 'BOT_RIGHTS', 'ADMIN_EXISTS')),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'UNKNOWN', 'SENT', 'FAILED')),
    message_id bigint,
    run_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'SENT') = (message_id IS NOT NULL))
);

CREATE INDEX telegram_setup_hint_due ON telegram_setup_hint (run_at) WHERE status = 'PENDING';

-- +goose Down
DROP TABLE telegram_setup_hint;
