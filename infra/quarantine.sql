-- Only after comparing the unmodified copy with the captains. No app running.
\set ON_ERROR_STOP on
BEGIN;
DO $$
BEGIN
    IF current_database() <> 'quizzy' OR current_user <> 'quizzy'
       OR current_setting('listen_addresses') <> '' OR inet_server_addr() IS NOT NULL
       OR current_setting('is_superuser') <> 'off' THEN
        RAISE EXCEPTION 'expected the isolated recovery database';
    END IF;
END $$;

-- A restored login may have been revoked since the snapshot.
UPDATE app_session SET expires_at=now() WHERE expires_at>now();

-- Reconcile each publication independently, including interrupted edits.
-- Leave existing UNKNOWN and all attempt, deduplication and quota evidence intact.
UPDATE delivery_job SET status='UNKNOWN', lease_until=NULL, updated_at=now(),
    last_error='review after restore'
WHERE status='SENDING' OR (kind='REFRESH_PIN' AND status IN ('PENDING','LEASED'));

-- A hold survives in registration. A delayed invitation from the snapshot
-- must not be sent again. Keep the delivery evidence and deduplication key.
-- Internal booking checks run while offline.
UPDATE delivery_job SET status='SUPERSEDED', lease_until=NULL, updated_at=now(),
    last_error='retired after restore'
WHERE status IN ('PENDING','LEASED') AND kind NOT IN ('REFRESH_PIN','BOOKING_CHECK')
    AND (run_at<=now() OR attempts>0 OR status='LEASED' OR kind='SEAT_OFFER'
        OR (kind='REMINDER' AND (payload->>'scheduledAt')::timestamptz<=now()));

UPDATE telegram_setup_hint SET status='FAILED', retry_blocked=true, updated_at=now()
WHERE status='PENDING';
COMMIT;

SELECT status, count(*) FROM delivery_job GROUP BY status ORDER BY status;
SELECT count(*) AS unresolved_inbox FROM telegram_inbox WHERE status<>'DONE';
-- Older pre-migration snapshots have no invitation addresses.
SELECT to_regclass('public.seat_offer_message') IS NOT NULL AS has_offers \gset
\if :has_offers
SELECT count(*) AS held_seats,
       count(*) FILTER (WHERE m.message_id IS NULL) AS without_confirmed_message
FROM registration r
LEFT JOIN seat_offer_message m ON m.team_id=r.team_id AND m.game_id=r.game_id
    AND m.dedupe_key='seat-offer:'||r.seat_offer_id AND m.registration_id=r.id::text
WHERE r.seat_offer_id IS NOT NULL;
\endif
