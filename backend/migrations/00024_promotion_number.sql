-- +goose Up
ALTER TABLE registration ADD COLUMN promotion_number bigint NOT NULL DEFAULT 0 CHECK (promotion_number >= 0);
-- The original queue used one key per registration. Its pending and
-- completed events both refer to the first promotion.
UPDATE registration SET promotion_number = 1 WHERE promoted_at IS NOT NULL;

-- +goose Down
ALTER TABLE registration DROP COLUMN promotion_number;
