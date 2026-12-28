-- Only after comparing the unmodified copy with the captains. No app running.
\set ON_ERROR_STOP on
BEGIN;
DO $$
BEGIN
    IF current_database() <> 'quizzy' OR current_user <> 'quizzy'
       OR current_setting('listen_addresses') <> '' THEN
        RAISE EXCEPTION 'expected the isolated recovery database';
    END IF;
END $$;

-- A restored login may have been revoked since the snapshot.
UPDATE app_session SET expires_at=now() WHERE expires_at>now();

-- Never treat a lost send response, or a potentially created pin, as a retry.
-- Leave existing UNKNOWN and all attempt, deduplication and quota evidence intact.
UPDATE delivery_job SET status='UNKNOWN', lease_until=NULL, updated_at=now(),
    last_error='review after restore'
WHERE status='SENDING' OR (kind='REFRESH_PIN' AND status IN ('PENDING','LEASED'));

-- A future retry can still be an overdue notification. Keep only future slots
-- that have never been attempted. Internal booking checks run while offline.
UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=now(),
    last_error='retired after restore'
WHERE status IN ('PENDING','LEASED') AND kind NOT IN ('REFRESH_PIN','BOOKING_CHECK')
    AND (run_at<=now() OR attempts>0 OR status='LEASED'
        OR (kind='REMINDER' AND (payload->>'scheduledAt')::timestamptz<=now()));

UPDATE telegram_setup_hint SET status='FAILED', retry_blocked=true, updated_at=now()
WHERE status='PENDING';
COMMIT;

SELECT status, count(*) FROM delivery_job GROUP BY status ORDER BY status;
SELECT count(*) AS unresolved_inbox FROM telegram_inbox WHERE status<>'DONE';
