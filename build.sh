#!/bin/sh
# Builds the matrix-max-puppet binary. CGO is required for the SQLite driver.
# GO: the go command to use (the Dockerfile cross-compiles with xx-go).
# TAG: the release this is, as in v0.1.0. Without it, the commit's Git tag; without one, the version gets
# the commit added (v0.1.0+dev.…).
set -e
MAUTRIX_VERSION=$(grep 'maunium.net/go/mautrix ' go.mod | awk '{ print $2 }')
TAG=${TAG:-$(git describe --exact-match --tags 2>/dev/null || true)}
COMMIT=$(git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_TIME=$(date -u +%Y-%m-%dT%H:%M:%SZ)
"${GO:-go}" build -ldflags="-s -w \
  -X main.Tag=$TAG \
  -X main.Commit=$COMMIT \
  -X main.BuildTime=$BUILD_TIME \
  -X maunium.net/go/mautrix.GoModVersion=$MAUTRIX_VERSION" \
  -o matrix-max-puppet ./cmd/matrix-max-puppet "$@"
