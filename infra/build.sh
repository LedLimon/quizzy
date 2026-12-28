#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
revision=$(git rev-parse --verify HEAD)
go_version=$(git show "$revision:backend/go.mod" | awk '$1 == "go" {print $2}')
git archive "$revision" backend web infra/nginx.conf |
  docker build -f backend/Dockerfile --build-arg GO_IMAGE="golang:$go_version-bookworm" \
    --build-arg REVISION="$revision" -t "quizzy:$revision" -
