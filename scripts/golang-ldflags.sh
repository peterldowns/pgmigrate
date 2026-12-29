#!/usr/bin/env bash
# Generates the linker flags needed to embed version information in the built
# CLI binaries.
#
# The result of this script is like
#
#   -X main.Version=0.0.6 -X main.Commit=19040ae
#
# and should be used like this:
#
#   ldflags=$(./scripts/golang-ldflags.sh)
#   go build -ldflags "$ldflags" ...
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

VERSION="${1:-}"
COMMIT="${2:-}"
if [ -z "$VERSION" ]; then
  VERSION="$(cat "${REPO_ROOT}/VERSION")"
fi
if [ -z "$COMMIT" ]; then
  COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo 'unknown')"
fi

package="github.com/peterldowns/pgmigrate/cmd/pgmigrate/shared"
echo "-X ${package}.Version=${VERSION} -X ${package}.Commit=${COMMIT}"
