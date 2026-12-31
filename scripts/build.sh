#!/usr/bin/env bash
# Build static binaries for Linux (amd64/arm64) and Windows (amd64/arm64 .exe).
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
VERSION="${VERSION:-dev}"
OUT="${OUT:-$ROOT/dist}"
mkdir -p "$OUT"
LDFLAGS="-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=${VERSION}"
for arch in amd64 arm64; do
  echo "building linux/${arch} version=${VERSION}"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" \
    -o "$OUT/mcp-hub-linux-${arch}" ./cmd/mcp-hub
done
# Host-platform binary for local runs (same build flags).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$OUT/mcp-hub" ./cmd/mcp-hub
# Windows executables (.exe)
for arch in amd64 arm64; do
  echo "building windows/${arch} version=${VERSION}"
  CGO_ENABLED=0 GOOS=windows GOARCH="$arch" go build -trimpath -ldflags "$LDFLAGS" \
    -o "$OUT/mcp-hub-windows-${arch}.exe" ./cmd/mcp-hub
done
(cd "$OUT" && sha256sum mcp-hub-linux-* mcp-hub-windows-*.exe mcp-hub > SHA256SUMS)
ls -lh "$OUT"
cat "$OUT/SHA256SUMS"
