#!/usr/bin/env bash
# Only for disposable Docker hosts. Use the same PG image as the app and CI.
set -euo pipefail
cd "$(dirname "$0")/.."
test -f infra/.local-drill/quizbot
image=$(docker build --quiet - <<'DOCKERFILE'
FROM postgres:16.14-alpine
RUN apk add --no-cache restic jq docker-cli
DOCKERFILE
)
docker run --rm --network none -e GOMAXPROCS=2 \
  -v /var/run/docker.sock:/var/run/docker.sock -v "$PWD/infra:/repo/infra:ro" \
  -w /repo "$image" bash infra/test-backup.sh infra/.local-drill/quizbot
