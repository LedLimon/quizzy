#!/usr/bin/env bash
# Run in a disposable Linux container with Docker CLI, restic, jq and no network.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
binary=${1:?static quizbot binary}
dir=$(mktemp -d /tmp/quizzy-drill-XXXXXXXX)
project=${dir##*/}
export QUIZZY_PROJECT=${project,,}
export EXTERNAL_DELIVERY_ENABLED=false APP_ENV=test
export RESTIC_REPOSITORY="$dir/repo" RESTIC_PASSWORD_FILE="$dir/key"
unset RESTIC_REPOSITORY_FILE RESTIC_PASSWORD RESTIC_PASSWORD_COMMAND BACKUP_KEEP_DAILY
printf 'synthetic-only-password\n' >"$RESTIC_PASSWORD_FILE"
restic init >/dev/null
db=
copy=
cleanup() {
  if [[ -n $copy ]]; then docker rm -fv "$copy" >/dev/null; fi
  if [[ -n $db ]]; then docker rm -fv "$db" >/dev/null; fi
}
trap cleanup EXIT
db=$(docker run --pull never --network none -d \
  --label "com.docker.compose.project=$QUIZZY_PROJECT" --label com.docker.compose.service=db \
  -e APP_ENV=test -e EXTERNAL_DELIVERY_ENABLED=false -e POSTGRES_HOST_AUTH_METHOD=trust \
  -e POSTGRES_USER=quizbot -e POSTGRES_DB=quizbot \
  -e DATABASE_URL=postgres://quizbot@127.0.0.1:5432/quizbot?sslmode=disable \
  postgres:16.14-alpine -c listen_addresses=127.0.0.1)
docker cp "$binary" "$db:/tmp/quizbot"
for attempt in {1..60}; do
  if docker exec "$db" pg_isready -q -h 127.0.0.1 -U quizbot; then break; fi
  sleep 1
done
docker exec "$db" /tmp/quizbot migrate
sql() { docker exec -i "$db" psql -XAtq -v ON_ERROR_STOP=1 -U quizbot; }
sql <<'SQL'
INSERT INTO team(name,chat_id,public_key) VALUES('private-north',-45001,'north'),('private-south',-45002,'south');
INSERT INTO app_user(telegram_user_id,name) VALUES(45003,'private-user');
INSERT INTO team_member(team_id,user_id,role,display_name,verified_at)
SELECT t.id,u.id,CASE WHEN public_key='north' THEN 'CAPTAIN' ELSE 'ADMIN' END,u.name,now()
FROM team t CROSS JOIN app_user u;
INSERT INTO game(team_id,title,starts_at,time_zone,details,min_to_book,capacity,waitlist_enabled,reminders,status)
SELECT id,'private-game',now()-interval '31 days','UTC','{}',1,1,true,'{}','PUBLISHED' FROM team WHERE public_key='north';
INSERT INTO registration(team_id,game_id,member_id,guest_name,added_by,status,queue_seq,left_at)
SELECT g.team_id,g.id,CASE WHEN n=1 THEN m.id END, CASE WHEN n>1 THEN 'private-guest'||n END,
 m.id,(ARRAY['MAIN','WAITLIST','LEFT'])[n],n,CASE WHEN n=3 THEN now() END
FROM game g JOIN team_member m ON m.team_id=g.team_id CROSS JOIN generate_series(1,3) n;
SQL
# Use the actual lifecycle worker to freeze the roster, with no external transport.
docker exec "$db" sh -ec '
  /tmp/quizbot serve > /tmp/serve.log 2>&1 &
  pid=$!
  for n in $(seq 1 30); do
    if [ "$(psql -XAtq -U quizbot -c "select count(*) from game where archived_at is not null")" = 1 ]; then
      kill -TERM "$pid"
      wait "$pid"
      exit 0
    fi
    sleep 1
  done
  exit 1'
sql <<'SQL'
UPDATE delivery_job SET created_at=now()-interval '75 sec' WHERE kind='REFRESH_PIN';
INSERT INTO delivery_job(team_id,kind,dedupe_key,status,run_at,lease_until,last_error)
SELECT t.id,'REMINDER',s,s,now()-interval '1 day',
  CASE WHEN s='SENDING' THEN now()+interval '1 min' END,CASE WHEN s='UNKNOWN' THEN 'private-error' END
FROM team t CROSS JOIN unnest(ARRAY['PENDING','SENDING','UNKNOWN']) s WHERE public_key='south';
INSERT INTO delivery_job(team_id,kind,dedupe_key,run_at,attempts)
SELECT id,kind,k,now()+interval '1 day',n FROM team CROSS JOIN (VALUES
    ('REMINDER','future',0),('REMINDER','retry',1),('SEAT_OFFER','delayed-offer',0)) v(kind,k,n)
WHERE public_key='south';
INSERT INTO telegram_inbox(update_id,kind,status,processed_at) VALUES(1,'setup','DONE',now());
INSERT INTO telegram_setup_hint(update_id,chat_id,reason) VALUES(1,-45002,'BOT_RIGHTS');
SQL
private='private-|synthetic-only|(^|[^0-9a-f])-?4500[123]([^0-9a-f]|$)'
backup() { bash infra/backup.sh "$@"; }
reject() {
  if backup "$@" >"$dir/rejected" 2>&1; then echo 'unsafe operation accepted' >&2; exit 1; fi
  if grep -Eq "$private" "$dir/rejected"; then exit 1; fi
}
EXTERNAL_DELIVERY_ENABLED=true reject daily
BACKUP_KEEP_DAILY=0 reject daily
APP_ENV=production reject daily
reject restore latest
# Simulate eight prior UTC days and a separate migration backup.
for day in {1..8}; do
  restic backup -q --host "$QUIZZY_PROJECT" --tag quizzy-daily --time "2020-01-0$day 12:00:00" \
    --stdin-from-command --stdin-filename quizzy.dump -- echo fixture
done
restic backup -q --host "$QUIZZY_PROJECT" --tag quizzy-pre-migrate --time "2020-01-01 11:00:00" \
  --stdin-from-command --stdin-filename quizzy.dump -- echo fixture
count() { restic snapshots --json --host "$QUIZZY_PROJECT" --tag "quizzy-$1" | jq length; }
backup daily >"$dir/daily"
[[ $(count daily) == 7 && $(count pre-migrate) == 1 ]]
snapshot=$(sed -n 's/^verified=//p' "$dir/daily")
[[ $snapshot =~ ^[0-9a-f]{64}$ ]]
printf 'wrong-synthetic-only\n' >"$dir/wrong"
RESTIC_PASSWORD_FILE="$dir/wrong" reject restore "$snapshot"
BACKUP_KEEP_DAILY=1 backup pre-migrate >"$dir/pre"
grep -Eq '^verified=[0-9a-f]{64}$' "$dir/pre"
[[ $(count daily) == 7 && $(count pre-migrate) == 1 ]]
backup restore "$snapshot" >"$dir/restore"
copy=$(sed -n 's/^isolated=//p' "$dir/restore")
[[ $copy =~ ^[0-9a-f]{64}$ && $copy != "$db" ]]
[[ $(docker inspect -f '{{.HostConfig.NetworkMode}}' "$copy") == none && -z $(docker port "$copy") ]]
docker exec "$copy" sh -ec 'test "$EXTERNAL_DELIVERY_ENABLED" = false'
if grep -Eq "$private" "$dir"/{daily,pre,restore}; then exit 1; fi
restored() { docker exec -i "$copy" psql -XAtq -v ON_ERROR_STOP=1 -U quizzy; }
for table in team team_member game registration delivery_job; do
  query="SELECT row_to_json(t) FROM $table t ORDER BY id"
  before=$(sql <<<"$query")
  after=$(restored <<<"$query")
  [[ -n $before && $before == "$after" ]]
done
[[ $(restored <<<'SELECT count(*) FROM registration') == 3 ]]
[[ $(restored <<<'SELECT count(*) FROM team') == 2 ]]
if sql <infra/quarantine.sql >/dev/null 2>&1; then exit 1; fi
for pass in 1 2; do
  restored <infra/quarantine.sql >/dev/null
  [[ $(restored <<<"SELECT dedupe_key FROM delivery_job WHERE status='PENDING'") == future ]]
  [[ $(restored <<<"SELECT status FROM delivery_job WHERE dedupe_key='delayed-offer'") == SUPERSEDED ]]
  [[ $(restored <<<"SELECT count(*) FROM delivery_job WHERE status='UNKNOWN' AND kind='REMINDER'") == 2 ]]
  [[ $(restored <<<"SELECT count(*) FROM delivery_job WHERE status='UNKNOWN' AND kind='REFRESH_PIN'") == 1 ]]
  [[ $(restored <<<"SELECT count(*) FROM telegram_setup_hint WHERE status='FAILED' AND retry_blocked") == 1 ]]
done
# Boot the actual binary on the recovered socket. No Telegram credentials,
# network, public ports, or change in delivery attempts are permitted.
docker cp "$binary" "$copy:/tmp/quizbot"
docker exec -e APP_ENV=test -e HTTP_ADDR=127.0.0.1:8080 \
  -e 'DATABASE_URL=postgres://quizzy@localhost/quizzy?host=/var/run/postgresql&sslmode=disable' \
  "$copy" sh -ec '
  /tmp/quizbot serve > /tmp/serve.log 2>&1 &
  pid=$!
  for n in $(seq 1 30); do
    if grep -q PIN_LAG /tmp/serve.log; then
      kill -TERM "$pid"
      wait "$pid"
      exit 0
    fi
    sleep 1
  done
  exit 1'
docker exec "$copy" cat /tmp/serve.log >"$dir/log"
if grep -Eq "$private" "$dir/log"; then exit 1; fi
jq -se 'map(select(.code=="PIN_LAG" and .seconds>60)) |
  any(.[]; .msg=="metric") and any(.[]; .msg=="alert") and
  (map(.requestId) | unique | length==1 and .[0]!=null)' "$dir/log" >/dev/null
[[ $(restored <<<"SELECT count(*) FROM delivery_job WHERE status='SENT' OR lease_until IS NOT NULL") == 0 ]]
[[ $(restored <<<"SELECT count(*) FROM game WHERE status='FINISHED' AND roster_snapshot IS NOT NULL") == 1 ]]
# A failed source command must neither commit a partial dump nor prune history.
docker exec "$db" psql -Xq -U quizbot -d postgres -c 'ALTER DATABASE quizbot RENAME TO unavailable'
BACKUP_KEEP_DAILY=1 reject daily
[[ $(count daily) == 7 && $(count unverified) == 0 ]]
# Corrupted repository data must not produce a usable restore.
find "$RESTIC_REPOSITORY/data" -type f -exec truncate -s 0 {} +
reject restore "$snapshot"
echo 'Verified daily and pre-migration snapshots, isolated restore, archive, roles and queue quarantine'
