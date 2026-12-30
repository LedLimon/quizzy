-- +goose Up
-- partial describes the run that supplied the facts. Review is per source
-- and can change without a new observation or a new version of those facts.
ALTER TABLE source_event ADD COLUMN review_reason text NOT NULL DEFAULT ''
    CHECK (review_reason IN ('', 'UNVERIFIED', 'SCHEDULE', 'DETAILS', 'PRICE'));

-- Older imports cannot tell which row raised a warning. Keep their existing
-- safeguard until the next successful observation of that particular key.
UPDATE source_event SET review_reason='UNVERIFIED' WHERE partial;

-- +goose Down
ALTER TABLE source_event DROP COLUMN review_reason;
