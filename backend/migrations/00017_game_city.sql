-- +goose Up
-- A short street address belongs to the city of the game, even after the
-- team changes its defaults. Leave finished and cancelled snapshots alone.
ALTER TABLE game ADD COLUMN city text CHECK (btrim(city) <> '');
UPDATE game g SET city = t.city
FROM team t WHERE t.id = g.team_id AND g.status IN ('DRAFT', 'PUBLISHED')
    AND btrim(t.city) <> '';

-- +goose Down
ALTER TABLE game DROP COLUMN city;
