-- +goose Up
-- Existing confirmations were made after publication.
ALTER TABLE game ADD COLUMN prebooked boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT game_prebooked_confirmed CHECK (NOT prebooked OR booking_status = 'CONFIRMED');

-- +goose Down
ALTER TABLE game DROP COLUMN prebooked;
