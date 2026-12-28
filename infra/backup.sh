#!/usr/bin/env bash
# Linux operator host. Only the DB service is used, never the app or its env.
set -euo pipefail
umask 077
export TZ=UTC
stage=configuration
clone=
cleanup() {
  local rc=$?
  if [[ -n $clone ]]; then
    docker rm -fv "$clone" >/dev/null || rc=1
  fi
  if ((rc)); then printf 'quizzy backup failed (%s)\n' "$stage" >&3; fi
  exit "$rc"
}
# Neither Docker, libpq nor repository errors are safe to forward to cron.
exec 3>&2 2>/dev/null
trap cleanup EXIT
mode=${1:-}
project=${QUIZZY_PROJECT:-}
keep=${BACKUP_KEEP_DAILY-7}
[[ $project =~ ^[a-z0-9][a-z0-9_-]*$ && $keep =~ ^[1-9][0-9]{0,3}$ ]]
[[ ${EXTERNAL_DELIVERY_ENABLED:-} == false ]]
[[ -f ${RESTIC_PASSWORD_FILE:-} && -s $RESTIC_PASSWORD_FILE && ! -v RESTIC_PASSWORD && ! -v RESTIC_PASSWORD_COMMAND ]]
[[ $(stat -Lc %a "$RESTIC_PASSWORD_FILE") =~ ^[46]00$ ]]
# Production: dedicated SSH alias (no inline credentials) and absolute remote path.
if [[ ! ${RESTIC_REPOSITORY:-} =~ ^sftp:[a-zA-Z0-9][a-zA-Z0-9._-]*:/[^[:space:]]+$ ]]; then
  [[ ${APP_ENV:-} == test && $project == quizzy-drill-* && $RESTIC_REPOSITORY =~ ^/tmp/quizzy-drill-[a-zA-Z0-9]+/repo$ ]]
fi
unset RESTIC_REPOSITORY_FILE RESTIC_HOST
repo() { restic --no-cache "$@"; }
service() {
  docker ps --no-trunc --quiet --filter "label=com.docker.compose.project=$project" \
    --filter "label=com.docker.compose.service=$1"
}
case "$mode" in
  daily|pre-migrate)
    [[ $# == 1 ]]
    stage=source
    source_id=$(service db)
    [[ $source_id =~ ^[0-9a-f]{64}$ ]]
    if [[ $mode == pre-migrate ]]; then
      running=$(service app)
      [[ -z $running ]]
    fi
    # Failed pg_dump must not leave a usable snapshot. Do not select "latest".
    stage=dump
    snapshot=$(repo backup --json --quiet --host "$project" --tag quizzy-unverified \
      --stdin-filename quizzy.dump --stdin-from-command -- \
      docker exec "$source_id" sh -ec \
      'exec pg_dump -w -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-acl --no-owner' |
      jq -er 'select(.message_type=="summary") | .snapshot_id')
    ;;
  restore)
    [[ $# == 2 && $2 =~ ^[0-9a-f]{64}$ ]]
    stage=selection
    snapshot=$2
    repo snapshots --json | jq -e --arg id "$snapshot" --arg project "$project" \
      'any(.[]; .id==$id and .hostname==$project and .paths==["/quizzy.dump"]
       and (.tags==["quizzy-daily"] or .tags==["quizzy-pre-migrate"]))' >/dev/null
    ;;
  *) exit 2 ;;
esac
[[ $snapshot =~ ^[0-9a-f]{64}$ ]]

# Never accept a restore DSN, an existing container or a shared data volume.
# PostgreSQL is reachable only over a socket inside the new container.
stage=isolated-postgres
clone=$(docker run -d --pull never --network none --log-driver none \
  --label "quizzy.recovery=$project" -e EXTERNAL_DELIVERY_ENABLED=false \
  -e POSTGRES_HOST_AUTH_METHOD=trust postgres:16.14-alpine -c listen_addresses=)
ready=false
for attempt in {1..60}; do
  if docker exec "$clone" sh -ec 'test "$(cat /proc/1/comm)" = postgres && pg_isready -q -U postgres'; then
    ready=true
    break
  fi
  sleep 1
done
[[ $ready == true ]]
docker exec "$clone" createuser -U postgres --no-superuser --no-createdb --no-createrole quizzy
docker exec "$clone" createdb -U postgres -O quizzy quizzy
stage=verify
repo dump "$snapshot" /quizzy.dump | docker exec -i "$clone" pg_restore \
  -U quizzy -d quizzy --single-transaction --exit-on-error --no-owner --no-acl
docker exec "$clone" psql -X -U quizzy -d quizzy -v ON_ERROR_STOP=1 -c '
  SELECT (SELECT max(version_id) FROM goose_db_version WHERE is_applied) AS schema,
         (SELECT count(*) FROM team) AS teams, (SELECT count(*) FROM game) AS games,
         (SELECT count(*) FROM team_member WHERE active) AS members,
         (SELECT count(*) FROM registration) AS registrations,
         (SELECT count(*) FROM delivery_job WHERE status=$$UNKNOWN$$) AS unknown;
  SELECT role, count(*) FROM team_member WHERE active GROUP BY role ORDER BY role;
  SELECT status, count(*) FROM registration GROUP BY status ORDER BY status;'

if [[ $mode == restore ]]; then
  printf 'isolated=%s\n' "$clone"
  clone= # Hand off only a complete, verified restore.
  exit 0
fi
stage=retention
verified=$(repo tag --quiet --json --set "quizzy-$mode" "$snapshot" |
  jq -er 'select(.message_type=="changed") | .new_snapshot_id')
[[ $verified =~ ^[0-9a-f]{64}$ ]]
policy=--keep-daily
if [[ $mode == pre-migrate ]]; then policy=--keep-last; fi
repo forget --host "$project" --tag "quizzy-$mode" --path /quizzy.dump \
  "$policy" "$keep" --prune >/dev/null
printf 'verified=%s\n' "$verified"
