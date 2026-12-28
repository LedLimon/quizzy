-- +goose Up
ALTER TABLE registration ADD COLUMN promotion_number bigint NOT NULL DEFAULT 0 CHECK (promotion_number >= 0);
-- The original queue used one key per registration. Its pending and
-- completed events both refer to the first promotion.
-- A later lifecycle migration may already have frozen historical rows.
-- Only live games can produce another promotion or deliver a pending one.
UPDATE registration r SET promotion_number = 1
FROM game g WHERE g.id = r.game_id AND g.team_id = r.team_id
    AND r.promoted_at IS NOT NULL AND g.roster_frozen_at IS NULL;

-- +goose Down
ALTER TABLE registration DROP COLUMN promotion_number;
