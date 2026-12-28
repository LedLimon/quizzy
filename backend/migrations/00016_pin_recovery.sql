-- +goose Up
-- Retain the dedupe key of work replaced by a newer schedule revision.
ALTER TABLE delivery_job ADD COLUMN pin_absent_at timestamptz,
    DROP CONSTRAINT delivery_job_status_check,
    ADD CONSTRAINT delivery_job_status_check
    CHECK (status IN ('PENDING', 'LEASED', 'SENDING', 'SENT', 'FAILED', 'UNKNOWN', 'SUPERSEDED'));

CREATE INDEX ix_delivery_pin ON delivery_job (team_id, status, updated_at DESC)
    WHERE kind = 'REFRESH_PIN';

-- +goose Down
DROP INDEX ix_delivery_pin;
UPDATE delivery_job SET status = 'FAILED', last_error = 'superseded' WHERE status = 'SUPERSEDED';
ALTER TABLE delivery_job DROP COLUMN pin_absent_at,
    DROP CONSTRAINT delivery_job_status_check,
    ADD CONSTRAINT delivery_job_status_check
    CHECK (status IN ('PENDING', 'LEASED', 'SENDING', 'SENT', 'FAILED', 'UNKNOWN'));
