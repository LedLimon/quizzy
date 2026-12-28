-- +goose Up
-- Earlier rows have no launch fingerprint. They cannot be authenticated
-- with the new bot-bound lookup key and expire through normal cleanup.
ALTER TABLE app_session ADD COLUMN launch_hash bytea;
CREATE INDEX app_session_revoked_launch_idx ON app_session (user_id, launch_hash)
    WHERE logout_key IS NOT NULL;

-- +goose Down
DROP INDEX app_session_revoked_launch_idx;
ALTER TABLE app_session DROP COLUMN launch_hash;
