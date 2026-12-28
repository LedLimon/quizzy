-- +goose Up
-- Older games have no historical city. The team may have moved even within
-- the same time zone. Keep their original address without an inferred prefix.
ALTER TABLE game ADD COLUMN city text CHECK (btrim(city) <> '');

-- +goose Down
ALTER TABLE game DROP COLUMN city;
