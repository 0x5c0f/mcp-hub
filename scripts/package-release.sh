#!/usr/bin/env bash
# Package prebuilt binaries in dist/ into release artifacts:
#   - mcp-hub_<version>_linux_{amd64,arm64}.tar.gz
#   - mcp-hub_<version>_windows_{amd64,arm64}.zip
#   - mcp-hub_<version>_linux_{amd64,arm64}.deb  (via nfpm)
#   - mcp-hub_<version>_linux_{amd64,arm64}.rpm  (via nfpm)
#   - SHA256SUMS (relative names)
# Usage: scripts/package-release.sh <version> [outdir]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
VERSION="${1:-}"
if [ -z "$VERSION" ]; then echo "usage: $0 <version> [outdir]" >&2; exit 2; fi
VERSION="${VERSION#v}"
OUT="${2:-$ROOT/release}"
BIN_DIR="${DIST:-$ROOT/dist}"
NFPM="${NFPM:-nfpm}"
mkdir -p "$OUT"
rm -f "$OUT"/mcp-hub_* "$OUT/SHA256SUMS"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Version/release metadata per package format:
#   stable 0.2.0      -> deb 0.2.0-1, rpm 0.2.0-1
#   rc     0.2.0-rc.1 -> deb 0.2.0~rc.1-1, rpm 0.2.0-0.rc.1
if [[ "$VERSION" =~ ^([0-9]+\.[0-9]+\.[0-9]+)-rc\.([0-9]+)$ ]]; then
  BASE="${BASH_REMATCH[1]}"
  RC="${BASH_REMATCH[2]}"
  DEB_VERSION="${BASE}~rc.${RC}"
  DEB_RELEASE="1"
  RPM_VERSION="${BASE}"
  RPM_RELEASE="0.rc.${RC}"
else
  DEB_VERSION="$VERSION"
  DEB_RELEASE="1"
  RPM_VERSION="$VERSION"
  RPM_RELEASE="1"
fi

stage_common() {
  local dir="$1"
  mkdir -p "$dir"
  cp "$ROOT/deploy/mcp-hub.service" "$dir/mcp-hub.service"
  cp "$ROOT/docs/config-template.yaml" "$dir/config.yaml.example"
  cp "$ROOT/README.md" "$ROOT/LICENSE" "$dir/"
}

# ---- Linux: static binaries -> tar.gz + deb + rpm ----
for arch in amd64 arm64; do
  bin="$BIN_DIR/mcp-hub-linux-${arch}"
  if [ ! -f "$bin" ]; then echo "missing $bin" >&2; exit 1; fi
  if command -v file >/dev/null 2>&1; then
    if ! file "$bin" | grep -qi 'statically linked'; then
      echo "error: $bin is not statically linked:" >&2
      file "$bin" >&2
      exit 1
    fi
  fi

  stage="$TMP/linux-${arch}"
  stage_common "$stage"
  cp "$bin" "$stage/mcp-hub"
  chmod 0755 "$stage/mcp-hub"
  tar -C "$stage" -czf "$OUT/mcp-hub_${VERSION}_linux_${arch}.tar.gz" .

  # nfpm expects package staging files relative to its config/cwd
  mkdir -p "$TMP/nfpm-${arch}"
  cp "$stage/mcp-hub" "$stage/mcp-hub.service" "$stage/config.yaml.example" "$stage/README.md" "$stage/LICENSE" "$TMP/nfpm-${arch}/"
  if command -v "$NFPM" >/dev/null 2>&1; then
    (cd "$TMP/nfpm-${arch}" && PKG_ARCH="$arch" PKG_VERSION="$DEB_VERSION" PKG_RELEASE="$DEB_RELEASE" \
      "$NFPM" package -f "$ROOT/packaging/nfpm.yaml" -p deb -t "$OUT/mcp-hub_${VERSION}_linux_${arch}.deb" >/dev/null)
    (cd "$TMP/nfpm-${arch}" && PKG_ARCH="$arch" PKG_VERSION="$RPM_VERSION" PKG_RELEASE="$RPM_RELEASE" \
      "$NFPM" package -f "$ROOT/packaging/nfpm.yaml" -p rpm -t "$OUT/mcp-hub_${VERSION}_linux_${arch}.rpm" >/dev/null)
  else
    echo "note: nfpm not found on PATH; skipping .deb/.rpm for linux/${arch}" >&2
  fi
done

# ---- Windows: zip ----
for arch in amd64 arm64; do
  exe="$BIN_DIR/mcp-hub-windows-${arch}.exe"
  if [ ! -f "$exe" ]; then echo "missing $exe" >&2; exit 1; fi
  stage="$TMP/windows-${arch}"
  mkdir -p "$stage"
  cp "$ROOT/docs/config-template.yaml" "$stage/config.yaml.example"
  cp "$ROOT/README.md" "$ROOT/LICENSE" "$stage/"
  cp "$exe" "$stage/mcp-hub.exe"
  if command -v zip >/dev/null 2>&1; then
    (cd "$stage" && zip -q -r "$OUT/mcp-hub_${VERSION}_windows_${arch}.zip" .)
  else
    python3 - "$stage" "$OUT/mcp-hub_${VERSION}_windows_${arch}.zip" <<'PY'
import os, sys, zipfile
stage, out = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(out, 'w', zipfile.ZIP_DEFLATED) as z:
    for root, _, files in os.walk(stage):
        for f in sorted(files):
            p = os.path.join(root, f)
            z.write(p, os.path.relpath(p, stage))
PY
  fi
done

# ---- checksums (relative names) ----
(cd "$OUT" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\n' | sort | xargs sha256sum > SHA256SUMS)
echo "release artifacts in $OUT:"
ls -lh "$OUT"
