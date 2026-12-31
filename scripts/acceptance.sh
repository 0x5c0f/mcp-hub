#!/usr/bin/env bash
# One-command local acceptance gate: fmt, vet (Linux+Windows), race tests, build, smoke.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
GO="${GO:-go}"
out="$(gofmt -l .)"
if [ -n "$out" ]; then echo "gofmt needs running:"; echo "$out"; exit 1; fi
$GO vet ./...
GOOS=windows GOARCH=amd64 $GO vet ./...
$GO test -race -count=1 ./...
VERSION="${VERSION:-ci}" ./scripts/build.sh
VERSION="${VERSION:-ci}" ./scripts/smoke.sh
echo "ACCEPTANCE OK"
