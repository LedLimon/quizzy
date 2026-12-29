-- +goose Up
UPDATE captain_task
SET status='DISMISSED', version=version+1, updated_at=clock_timestamp()
WHERE kind='SEAT_CONFLICT' AND status='OPEN';

-- A SENDING job may already have reached Telegram. Preserve its outcome
-- and the history of earlier attempts, including uncertain deliveries.
UPDATE delivery_job
SET status='SUPERSEDED', lease_until=NULL, updated_at=clock_timestamp()
WHERE kind IN ('SEAT_CONFLICT','SEAT_REMOVED') AND status IN ('PENDING','LEASED');

-- +goose Down
-- Never reopen stale tasks or replay cancelled notifications.
