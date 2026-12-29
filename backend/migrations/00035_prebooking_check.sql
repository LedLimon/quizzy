-- +goose Up
-- Remember even a successful check with no captain task. Only moving the
-- kickoff starts a new check, not editing the venue or player reminders.
ALTER TABLE game ADD COLUMN prebooking_checked boolean NOT NULL DEFAULT false;

UPDATE game g SET prebooking_checked=true
WHERE g.prebooked AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL
  AND EXISTS (SELECT FROM delivery_job j WHERE j.team_id=g.team_id AND j.game_id=g.id
      AND j.kind='BOOKING_CHECK' AND j.payload->>'ruleId'='dayBefore'
      AND j.run_at=g.starts_at-interval '24 hours' AND j.status='SENT');

-- Retire premature warnings left by roster changes before this migration.
WITH retired AS (
    UPDATE captain_task c SET status='DISMISSED', version=c.version+1, updated_at=clock_timestamp()
    FROM game g WHERE (c.team_id,c.game_id)=(g.team_id,g.id)
      AND c.kind='LOW_ROSTER' AND c.status='OPEN' AND g.prebooked
      AND g.status='PUBLISHED' AND g.roster_frozen_at IS NULL
      AND (NOT g.prebooking_checked OR EXISTS (
          SELECT FROM captain_task d WHERE d.game_id=g.id AND d.kind='CHECK_BOOKING' AND d.status='OPEN'))
    RETURNING c.reason_key
)
UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=clock_timestamp()
WHERE dedupe_key IN (SELECT reason_key FROM retired) AND status IN ('PENDING','LEASED');

-- Older publications made inside the last day have no scheduled check.
INSERT INTO delivery_job(team_id, game_id, kind, dedupe_key, payload, run_at)
SELECT team_id, id, 'BOOKING_CHECK', 'BOOKING_CHECK:'||id||':'||timing_version||':dayBefore',
    jsonb_build_object('timingVersion', timing_version, 'ruleId', 'dayBefore', 'scheduledAt', starts_at-interval '24 hours'),
    starts_at-interval '24 hours'
FROM game WHERE prebooked AND NOT prebooking_checked AND status='PUBLISHED'
    AND roster_frozen_at IS NULL AND starts_at>now() AND starts_at<=now()+interval '24 hours'
ON CONFLICT (dedupe_key) DO NOTHING;

-- +goose Down
ALTER TABLE game DROP COLUMN prebooking_checked;
