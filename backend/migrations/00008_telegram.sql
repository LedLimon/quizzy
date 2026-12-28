-- +goose Up
ALTER TABLE team
    ADD COLUMN migrated_from_chat_id bigint UNIQUE,
    ADD COLUMN bot_can_deliver boolean NOT NULL DEFAULT true,
    ADD COLUMN bot_checked_at timestamptz,
    ADD COLUMN bot_update_id bigint;

CREATE TABLE telegram_inbox (
    update_id bigint PRIMARY KEY,
    kind text NOT NULL,
    payload jsonb,
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'PROCESSING', 'DONE')),
    attempts integer NOT NULL DEFAULT 0,
    run_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    processed_at timestamptz,
    CHECK ((status = 'PROCESSING') = (lease_until IS NOT NULL)),
    CHECK ((status = 'DONE') = (processed_at IS NOT NULL)),
    CHECK ((status = 'DONE') = (payload IS NULL))
);

CREATE INDEX telegram_inbox_due ON telegram_inbox (run_at) WHERE status = 'PENDING';
CREATE INDEX telegram_inbox_expired ON telegram_inbox (lease_until) WHERE status = 'PROCESSING';

-- +goose Down
DROP TABLE telegram_inbox;
ALTER TABLE team
    DROP COLUMN bot_update_id,
    DROP COLUMN bot_checked_at,
    DROP COLUMN bot_can_deliver,
    DROP COLUMN migrated_from_chat_id;
