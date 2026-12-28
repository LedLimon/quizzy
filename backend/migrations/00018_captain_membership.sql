-- +goose Up
-- Before a first login there is no member row to version. Invalidate pending
-- first grants for that chat without retaining the identities of non-users.
CREATE TABLE telegram_unbound_membership (
    chat_id bigint PRIMARY KEY,
    revision bigint NOT NULL
);

ALTER TABLE team_member
    ADD COLUMN member_event_joined boolean,
    ADD COLUMN revoked_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN revoked_before timestamptz;

ALTER TABLE game
    ADD COLUMN captain_member_version bigint NOT NULL DEFAULT 0,
    ADD COLUMN captain_assigned_at timestamptz;

-- Older deployments recorded a return in joined_at and explicit transfers in
-- the audit log. Ordinary game edits must never count as a new assignment.
-- Inactive captains have no surviving grants to backfill.
UPDATE team_member
SET revoked_version = version,
    revoked_before = greatest(member_event_at + interval '1 second', joined_at)
WHERE NOT active OR member_event_at IS NOT NULL OR joined_at > created_at;

-- Schema 13 had no joined_at. A departure and reactivation advanced the
-- member version without a role audit. Migration 14 used created_at for
-- all active members, so an unexplained increment can hide a prior break.
-- Only trust assignments after the last known presence in that case.
UPDATE team_member m
SET revoked_version = m.version, revoked_before = m.verified_at + interval '1 microsecond'
WHERE m.active AND m.joined_at = m.created_at AND m.member_event_at IS NULL
    AND m.version > 1 AND m.version > 1 + (
        SELECT count(*) FROM audit_log a
        WHERE a.team_id = m.team_id AND a.entity_type = 'team_member' AND a.entity_id = m.id
            AND (a.action = 'ROLE_CHANGED'
                OR (a.action = 'ADMIN_RECOVERED' AND a.created_at <> m.created_at))
    );

UPDATE game g
SET captain_assigned_at = coalesce((
    SELECT max(a.created_at) FROM audit_log a
    WHERE a.team_id = g.team_id AND a.entity_type = 'GAME' AND a.entity_id = g.id
        AND a.action IN ('GAME_DRAFT_EDITED', 'GAME_EDITED') AND a.changes->'fields' ? 'captainId'
), g.created_at)
FROM team_member m
WHERE m.team_id = g.team_id AND m.id = g.captain_id AND m.active AND g.archived_at IS NULL;

-- A grant made after processing a break wins even within the same second.
-- A grant made before a delayed update must be strictly newer than the gap.
CREATE FUNCTION current_captain(g game, m team_member) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
    SELECT g.team_id = m.team_id AND g.captain_id = m.id AND m.active
        AND (g.captain_member_version >= m.revoked_version OR g.captain_assigned_at >= m.revoked_before)
$$;

-- +goose Down
DROP FUNCTION current_captain(game, team_member);
ALTER TABLE game DROP COLUMN captain_assigned_at, DROP COLUMN captain_member_version;
ALTER TABLE team_member DROP COLUMN revoked_before, DROP COLUMN revoked_version, DROP COLUMN member_event_joined;
DROP TABLE telegram_unbound_membership;
