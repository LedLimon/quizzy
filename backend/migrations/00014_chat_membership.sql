-- +goose Up
-- Telegram can upgrade a group before its first /setup has committed.
CREATE TABLE telegram_chat_migration (
    old_chat_id bigint PRIMARY KEY,
    new_chat_id bigint NOT NULL UNIQUE,
    CHECK (old_chat_id < 0 AND new_chat_id < 0 AND old_chat_id <> new_chat_id)
);

INSERT INTO telegram_chat_migration (old_chat_id, new_chat_id)
SELECT migrated_from_chat_id, chat_id FROM team WHERE migrated_from_chat_id IS NOT NULL;

-- A presence check alone says nothing about when an existing role was granted.
ALTER TABLE team_member
    ADD COLUMN joined_at timestamptz,
    ADD COLUMN role_granted_at timestamptz,
    ADD COLUMN member_event_at timestamptz,
    ADD COLUMN member_update_id bigint;

UPDATE team_member m
SET joined_at = m.created_at,
    role_granted_at = CASE WHEN m.role <> 'PLAYER' THEN coalesce((
        SELECT max(a.created_at) FROM audit_log a
        WHERE a.team_id = m.team_id AND a.entity_type = 'team_member' AND a.entity_id = m.id
          AND a.action IN ('ROLE_CHANGED', 'ADMIN_RECOVERED') AND a.changes->>'role' = m.role
    ), m.created_at) END
WHERE m.active;

-- +goose Down
ALTER TABLE team_member
    DROP COLUMN member_update_id,
    DROP COLUMN member_event_at,
    DROP COLUMN role_granted_at,
    DROP COLUMN joined_at;
DROP TABLE telegram_chat_migration;
