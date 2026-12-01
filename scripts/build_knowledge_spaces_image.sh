#!/bin/bash
# Build the knowledge-spaces app image used by the PixLab integrated deployment.
#
#   scripts/build_knowledge_spaces_image.sh [base-image-tag] [new-image-tag]
#
# The image must carry the migrations from this tree next to the binary: the
# upstream database is at v137 and the fork extension chain adds 000002. A stale
# migrations/ directory in the base image silently skips the extension chain
# (or fails with duplicate/unknown versions), so this script removes the base
# image's copy and installs the current one.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE_IMAGE="${1:-weknora-app:doc-update-20261201}"
NEW_IMAGE="${2:-weknora-app:knowledge-spaces}"
BUILD_DIR="$(mktemp -d)"
trap 'rm -rf "$BUILD_DIR"' EXIT

echo "== build server binary =="
(cd "$ROOT" && go build -o "$BUILD_DIR/WeKnora" ./cmd/server)

echo "== assemble image context =="
cp -r "$ROOT/migrations" "$BUILD_DIR/migrations"
cat > "$BUILD_DIR/Dockerfile" <<EOF
FROM ${BASE_IMAGE}
COPY WeKnora /app/WeKnora
RUN rm -rf /app/migrations
COPY migrations /app/migrations
EOF

echo "== build ${NEW_IMAGE} =="
docker build -f "$BUILD_DIR/Dockerfile" -t "$NEW_IMAGE" "$BUILD_DIR"
echo "built ${NEW_IMAGE}; verify the startup log says:"
echo "  Fork extension migrations are up to date (version: 2)"
