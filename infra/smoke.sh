#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1
REVISION=$(git rev-parse HEAD)
export REVISION
project="quizzy-smoke-$$-$RANDOM"
port=${1:?loopback HTTPS port}
dir="infra/.local-$project"
# Shell variables take precedence over --env-file. Never inherit developer credentials.
unset APP_ENV DATABASE_URL POSTGRES_PASSWORD POSTGRES_DB POSTGRES_USER POSTGRES_PORT \
  TELEGRAM_BOT_TOKEN TELEGRAM_BOT_USERNAME TELEGRAM_WEBHOOK_SECRET MINI_APP_SHORT_NAME \
  TELEGRAM_API_ID TELEGRAM_API_HASH \
  HTTPS_PORT HTTPS_BIND TLS_DIR PUBLIC_BASE_URL TEST_CHAT_IDS EXTERNAL_DELIVERY_ENABLED \
  DEFAULT_TIME_ZONE IMPORT_SPB_ENABLED IMPORT_INTERVAL IMPORT_HORIZON_DAYS PIN_FORMAT
bash infra/local.sh "$project" "$port"
compose() {
  docker compose -p "$project" --env-file "$dir/.env" -f infra/compose.yaml \
    -f infra/compose.https.yaml -f infra/compose.stub.yaml "$@"
}
sql() {
  compose exec -T db psql -U quizbot -d "${2:-quizbot}" -At -v ON_ERROR_STOP=1 -c "$1"
}
check_logs() {
  local logs
  logs=$(compose logs)
  if grep -E 'synthetic-db-only|4400:synthetic-only|synthetic_webhook_only|quizzy_session=|initData' <<<"$logs" >/dev/null; then
    echo "sensitive data in logs" >&2
    exit 1
  fi
}
trap 'compose down --volumes' EXIT
compose up --wait db
sql 'CREATE DATABASE smoke_fault'
sql 'CREATE TABLE app_user (sentinel int)' smoke_fault
fault_url=$(sed -n '/^DATABASE_URL=/ { s/^DATABASE_URL=//; s|/quizbot?|/smoke_fault?|; p; }' "$dir/.env")
if DATABASE_URL="$fault_url" compose up --wait --wait-timeout 60; then
  echo "unexpected success with a conflicting migration" >&2
  exit 1
fi
[[ $(docker inspect -f '{{.State.ExitCode}}' "$(compose ps -aq app)") == 1 ]]
[[ -z $(compose ps -q --status running proxy) ]]
compose logs db | grep -F 'relation "app_user" already exists' >/dev/null
[[ $(sql 'SELECT count(*) FROM goose_db_version WHERE version_id > 0' smoke_fault) == 0 ]]
check_logs
echo 'Migration failure stopped startup'

check_release() {
  compose up --wait --wait-timeout 90
  for service in app proxy; do
    [[ $(docker inspect -f '{{.Config.Image}}' "$(compose ps -q "$service")") == "quizzy:$REVISION" ]]
  done
  for service in app db stub; do
    [[ -z $(docker port "$(compose ps -q "$service")") ]]
  done
  [[ $(docker network inspect -f '{{.Internal}}' "${project}_database") == true ]]
  [[ $(docker network inspect -f '{{.Internal}}' "${project}_backend") == true ]]
  [[ $(compose exec -T app wget -qO- http://127.0.0.1:8080/healthz) == ok ]]
  migrations=(backend/migrations/*.sql)
  [[ $(sql 'SELECT count(*) FROM goose_db_version WHERE version_id > 0 AND is_applied') == ${#migrations[@]} ]]
  node web/https-smoke.mjs "$port" "$dir/web.crt"
  check_logs
  echo "Verified $REVISION"
}
check_release
if [[ -n ${2:-} ]]; then
  REVISION=$(git rev-parse --verify "$2^{commit}")
  compose stop proxy app
  check_release
  [[ $(sql 'SELECT count(*) FROM app_session WHERE logout_key IS NOT NULL') -ge 2 ]]
  echo "Rollback preserved sessions"
fi
