#!/usr/bin/env bash
# Generate throwaway inputs for the isolated Compose project only.
set -euo pipefail
cd "$(dirname "$0")"
export MSYS_NO_PATHCONV=1
umask 077
dir=".local-${1:?project name}"
port=${2:?loopback HTTPS port}
[[ $1 =~ ^[a-z][a-z0-9-]+$ && $port =~ ^[1-9][0-9]{3,4}$ ]]
mkdir "$dir"
for pair in web:IP:127.0.0.1 db:DNS:db stub:DNS:api.telegram.org; do
  name=${pair%%:*}
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3 -subj "/CN=$name" \
    -addext "subjectAltName=${pair#*:}" -keyout "$dir/$name.key" -out "$dir/$name.crt"
done
chmod 644 "$dir"/*.crt
cat > "$dir/.env" <<EOF
APP_ENV=test
TLS_DIR=./$dir
HTTPS_PORT=$port
HTTPS_BIND=127.0.0.1
PUBLIC_BASE_URL=https://127.0.0.1:$port
POSTGRES_PASSWORD=synthetic-db-only
DATABASE_URL=postgres://quizbot:synthetic-db-only@db:5432/quizbot?sslmode=verify-full&sslrootcert=/tls/db.crt
TELEGRAM_BOT_TOKEN=4400:synthetic-only
TELEGRAM_BOT_USERNAME=quizzy_stub_bot
TELEGRAM_WEBHOOK_SECRET=synthetic_webhook_only
MINI_APP_SHORT_NAME=quiz
TEST_CHAT_IDS=-4401,-4402
EXTERNAL_DELIVERY_ENABLED=true
EOF
