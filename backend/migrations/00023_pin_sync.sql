-- +goose Up
-- Between sending a message and pinning it the message already exists.
-- Keep this evidence across retries and supersession, independently of
-- operator reviews. An observation without an ID means confirmed deletion.
ALTER TABLE delivery_attempt
    ADD COLUMN pin_observed_at timestamptz,
    ADD COLUMN pin_message_id bigint CHECK (pin_message_id > 0),
    ADD CHECK (pin_message_id IS NULL OR pin_observed_at IS NOT NULL);

ALTER TABLE delivery_job ADD COLUMN pin_hash bytea;

-- +goose Down
ALTER TABLE delivery_job DROP COLUMN pin_hash;
ALTER TABLE delivery_attempt DROP COLUMN pin_message_id, DROP COLUMN pin_observed_at;
