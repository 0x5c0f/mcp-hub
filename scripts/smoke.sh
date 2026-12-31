#!/usr/bin/env bash
# End-to-end smoke test using compiled binaries (never `go run`).
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
VERSION="${VERSION:-0.1.0-smoke}"
DIST="$ROOT/dist"
TMP="$(mktemp -d)"
trap 'cleanup' EXIT
HUB_PID=""
MOCK_PID=""

cleanup() {
  if [ -n "$HUB_PID" ] && kill -0 "$HUB_PID" 2>/dev/null; then kill -TERM "$HUB_PID" 2>/dev/null || true; wait "$HUB_PID" 2>/dev/null || true; fi
  if [ -n "$MOCK_PID" ] && kill -0 "$MOCK_PID" 2>/dev/null; then kill -TERM "$MOCK_PID" 2>/dev/null || true; wait "$MOCK_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}

free_port() {
  python3 - <<'PY'
import socket
s=socket.socket(); s.bind(('127.0.0.1',0)); print(s.getsockname()[1]); s.close()
PY
}

echo "== build =="
mkdir -p "$DIST"
mkdir -p "$TMP/bin"
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=${VERSION}" -o "$DIST/mcp-hub" ./cmd/mcp-hub
CGO_ENABLED=0 go build -trimpath -o "$TMP/bin/mock-upstream" ./examples/mock-upstream
CGO_ENABLED=0 go build -trimpath -o "$TMP/bin/smoke-client" ./examples/smoke-client
"$DIST/mcp-hub" version
echo

echo "== token generation =="
GEN="$("$DIST/mcp-hub" token generate --name smoke --profile default)"
TOKEN="$(printf '%s\n' "$GEN" | sed -n 's/^token: //p')"
HASH_LINE="$(printf '%s\n' "$GEN" | sed -n 's/^token_hash: //p')"
HASH="${HASH_LINE//\"/}"
echo "generated token (redacted) and hash"
HASH2="$(printf '%s\n' "$TOKEN" | "$DIST/mcp-hub" token hash)"
if [ "$HASH2" != "$HASH" ]; then echo "token hash mismatch" >&2; exit 1; fi
echo "token hash verified"
echo

MOCK_PORT="$(free_port)"
HUB_PORT="$(free_port)"
cat > "$TMP/config.yaml" <<EOF
version: 1
server:
  listen: "127.0.0.1:${HUB_PORT}"
  mcp_path: "/mcp"
auth:
  enabled: true
  tokens:
    - name: smoke
      profile: default
      token_hash: "${HASH}"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    collapse:
      enabled: true
      threshold: 10
observability:
  log:
    level: info
    format: json
upstreams:
  - name: mock
    transport: streamable_http
    url: "http://127.0.0.1:${MOCK_PORT}/mcp"
    allow_private: true
    critical: true
    call_timeout: 5s
EOF

echo "== check-config =="
"$DIST/mcp-hub" check-config --config "$TMP/config.yaml"
"$DIST/mcp-hub" check-config --config "$TMP/config.yaml" --json
echo

echo "== start mock upstream on ${MOCK_PORT} =="
"$TMP/bin/mock-upstream" -http "127.0.0.1:${MOCK_PORT}" >"$TMP/mock.log" 2>&1 &
MOCK_PID=$!
sleep 0.3

echo "== start mcp-hub on ${HUB_PORT} =="
"$DIST/mcp-hub" serve --config "$TMP/config.yaml" >"$TMP/hub.log" 2>&1 &
HUB_PID=$!

# wait health
for i in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${HUB_PORT}/healthz" >/dev/null 2>&1; then break; fi
  sleep 0.1
done
echo "healthz: $(curl -fsS "http://127.0.0.1:${HUB_PORT}/healthz")"
# wait ready (critical upstream prewarmed)
READY=""
for i in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${HUB_PORT}/readyz" >/dev/null 2>&1; then READY="$(curl -fsS "http://127.0.0.1:${HUB_PORT}/readyz")"; break; fi
  sleep 0.1
done
if [ -z "$READY" ]; then echo "readyz never became ready" >&2; cat "$TMP/hub.log" >&2; exit 1; fi
echo "readyz: $READY"
echo

echo "== MCP modern client (2026-07-28) =="
"$TMP/bin/smoke-client" -url "http://127.0.0.1:${HUB_PORT}/mcp" -token "$TOKEN"
echo

echo "== MCP legacy client (2025-11-25) =="
"$TMP/bin/smoke-client" -legacy -url "http://127.0.0.1:${HUB_PORT}/mcp" -token "$TOKEN"
echo

echo "== metrics =="
METRICS="$(curl -fsS -H "Authorization: Bearer ${TOKEN}" "http://127.0.0.1:${HUB_PORT}/metrics")"
for name in mcp_hub_requests_total mcp_hub_request_duration_seconds mcp_hub_upstream_status mcp_hub_upstream_errors_total mcp_hub_active_processes mcp_hub_active_requests mcp_hub_tools_total mcp_hub_circuit_breaker_state; do
  if ! printf '%s' "$METRICS" | grep -q "^# HELP ${name}\|^${name}"; then echo "missing metric $name" >&2; exit 1; fi
done
echo "all required metric families present"
echo

echo "== unauthorized check =="
CODE="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${HUB_PORT}/mcp")"
[ "$CODE" = "401" ] || { echo "expected 401 without token, got $CODE" >&2; exit 1; }
echo "401 verified"
echo

echo "== SIGTERM graceful shutdown =="
kill -TERM "$HUB_PID"
wait "$HUB_PID"
HUB_PID=""
echo "mcp-hub exited cleanly"
echo

echo "== hub log (tail) =="
tail -n 5 "$TMP/hub.log"
echo "SMOKE OK"
