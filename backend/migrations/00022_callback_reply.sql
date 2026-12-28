-- +goose Up
-- Redelivery may follow a completed callback. Keep its non-identifying
-- reply bound to the exact event without retaining the sender or query ID.
ALTER TABLE telegram_inbox
    ADD COLUMN callback_fingerprint bytea,
    ADD COLUMN callback_answer text;

-- +goose Down
ALTER TABLE telegram_inbox
    DROP COLUMN callback_answer,
    DROP COLUMN callback_fingerprint;
