#!/usr/bin/env bash
# Repeatable build + test gate for an upstream sync.
#
# Usage (from the repository root, inside WSL or any Linux shell with docker):
#   scripts/upstream-sync/verify.sh
#
# It runs the backend build, the database/handler/service/type tests and the
# frontend type-check + both bundles. The three-mode E2E suite is separate
# (e2e/upstream-sync) because it needs a running stack.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GO_IMAGE="${GO_IMAGE:-golang:1.26-bookworm}"
GO_CONTAINER="${GO_CONTAINER:-wk-verify}"

echo "== backend: go build + unit tests (container: $GO_IMAGE)"
docker rm -f "$GO_CONTAINER" >/dev/null 2>&1 || true
docker run -d --name "$GO_CONTAINER" \
  -v "$REPO_ROOT:/src" -w /src \
  -e GOPROXY="${GOPROXY:-https://goproxy.cn,direct}" \
  -e GOFLAGS=-mod=mod \
  "$GO_IMAGE" sleep infinity >/dev/null

cleanup() { docker rm -f "$GO_CONTAINER" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker exec "$GO_CONTAINER" bash -lc '
  set -e
  sed -i "s@deb.debian.org@mirrors.tencent.com@" /etc/apt/sources.list.d/debian.sources 2>/dev/null || true
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq libsqlite3-dev >/dev/null
  git config --global --add safe.directory /src
  go build -buildvcs=false ./...
  go test -buildvcs=false ./internal/database/ ./internal/handler/ ./internal/types/
'

echo "== backend: PostgreSQL migration drill (optional: set WEKNORA_MIGRATION_TEST_POSTGRES_DSN)"
if [[ -n "${WEKNORA_MIGRATION_TEST_POSTGRES_DSN:-}" ]]; then
  docker exec -e WEKNORA_MIGRATION_TEST_POSTGRES_DSN="$WEKNORA_MIGRATION_TEST_POSTGRES_DSN" \
    -w /src "$GO_CONTAINER" go test -buildvcs=false -run TestPostgres ./internal/database/
else
  echo "   skipped (no WEKNORA_MIGRATION_TEST_POSTGRES_DSN)"
fi

echo "== frontend: type-check + main bundle + workbench bundle"
cd "$REPO_ROOT/frontend"
npm run type-check
npm run build

echo "== done"
echo "Next: e2e/upstream-sync (docker compose up -d && python run_e2e.py)"
