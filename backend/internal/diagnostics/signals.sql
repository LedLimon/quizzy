-- Only a confirmed message in the current chat counts as a rendered revision.
-- Track the whole gap even when newer edits supersede pending work.
WITH pins AS (
    SELECT j.team_id, j.publication_id, j.game_id, j.created_at, j.status,
        a.chat_id, j.message_id,
        CASE WHEN j.payload->>'revision' ~ '^[0-9]{1,18}$'
            THEN (j.payload->>'revision')::bigint END AS revision
    FROM delivery_job j LEFT JOIN delivery_attempt a ON a.job_id=j.id AND a.attempt=j.attempts
    WHERE j.kind='REFRESH_PIN'
), rendered AS (
    -- Older installations may still have only a team-wide history.
    SELECT t.id, NULL::uuid AS publication_id, t.schedule_revision, t.updated_at,
        coalesce(max(p.revision) FILTER (WHERE p.status='SENT'
            AND p.chat_id=t.chat_id AND p.message_id>0), 0) AS revision
    FROM team t LEFT JOIN pins p ON p.team_id=t.id AND p.publication_id IS NULL
    WHERE t.status='ACTIVE' AND NOT EXISTS (SELECT FROM publication WHERE team_id=t.id)
    GROUP BY t.id
    UNION ALL
    -- A newer post cannot close the delivery gap of an older one.
    SELECT t.id, p.id, p.revision, p.created_at,
        coalesce(CASE WHEN p.chat_id=t.chat_id AND p.message_id IS NOT NULL THEN p.rendered_revision END, 0)
    FROM publication p JOIN team t ON t.id=p.team_id
    WHERE t.status='ACTIVE' AND (p.message_id IS NOT NULL OR EXISTS (
        SELECT FROM game g WHERE g.team_id=t.id AND g.publication_id=p.id AND g.status='PUBLISHED'))
), gaps AS (
    SELECT DISTINCT ON (r.id) r.id, p.game_id, coalesce(p.created_at,r.updated_at) AS since
    FROM rendered r LEFT JOIN pins p ON p.team_id=r.id AND p.revision>r.revision
        AND p.publication_id IS NOT DISTINCT FROM r.publication_id
    WHERE r.schedule_revision>r.revision
    ORDER BY r.id,coalesce(p.created_at,r.updated_at)
), due AS (
    SELECT team_id, game_id,
        CASE WHEN kind='BOOKING_CHECK' THEN 'BOOKING_CHECK_LAG' ELSE 'NOTIFICATION_LAG' END AS signal,
        CASE WHEN kind IN ('REMINDER','BOOKING_CHECK') AND pg_input_is_valid(payload->>'scheduledAt','timestamptz')
            THEN (payload->>'scheduledAt')::timestamptz
            WHEN attempts>0 AND kind NOT IN ('REMINDER','BOOKING_CHECK') THEN least(created_at,run_at)
            ELSE run_at END AS scheduled
    FROM delivery_job WHERE kind<>'REFRESH_PIN' AND status IN ('PENDING','LEASED','SENDING')
)
SELECT 'PIN_LAG' AS signal, id AS team_id, game_id, 1::bigint AS items,
    extract(epoch FROM now()-since)::float8 AS seconds FROM gaps
UNION ALL
SELECT signal, team_id, game_id, count(*),
    extract(epoch FROM now()-min(scheduled)) FROM due WHERE scheduled<=now() GROUP BY signal,team_id,game_id
UNION ALL
SELECT 'UNKNOWN', team_id, game_id, count(*), 0
    FROM delivery_job WHERE status='UNKNOWN' GROUP BY team_id,game_id
UNION ALL
SELECT 'HINT_UNKNOWN', t.id, NULL, count(*), 0
    FROM telegram_setup_hint h LEFT JOIN team t ON t.chat_id=h.chat_id
    WHERE h.status='UNKNOWN' GROUP BY t.id
UNION ALL
SELECT 'ACCESS_DENIED', id, NULL, 1, 0 FROM team
    WHERE status='ACTIVE' AND NOT (bot_can_deliver AND bot_can_send)
UNION ALL
SELECT 'CHAT_CONFLICT', t.id, NULL, count(*), 0
    FROM telegram_chat_conflict c LEFT JOIN team t
    ON t.chat_id IN (c.old_chat_id,c.new_chat_id) OR t.migrated_from_chat_id IN (c.old_chat_id,c.new_chat_id)
    GROUP BY t.id
