#!/usr/bin/env bash
# Interactive local demo: starts examples/mock-upstream (HTTP) and mcp-hub on
# fixed loopback ports with a freshly generated token. Press Ctrl+C to stop.
UNDO=0
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
DIST="$ROOT/dist"
HUB_PORT="${MCP_HUB_DEMO_PORT:-18080}"
MOCK_PORT="${MCP_HUB_DEMO_MOCK_PORT:-18081}"
TMP="$(mktemp -d)"
HUB_PID=""
MOCK_PID=""

cleanup() {
  if [ -n "$HUB_PID" ] && kill -0 "$HUB_PID" 2>/dev/null; then kill -TERM "$HUB_PID" 2>/dev/null || true; wait "$HUB_PID" 2>/dev/null || true; fi
  if [ -n "$MOCK_PID" ] && kill -0 "$MOCK_PID" 2>/dev/null; then kill -TERM "$MOCK_PID" 2>/dev/null || true; wait "$MOCK_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT INT TERM

export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
mkdir -p "$TMP/bin"
if [ ! -x "$DIST/mcp-hub" ]; then
  echo "dist/mcp-hub not found; building..."
  mkdir -p "$DIST"
  CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=0.2.0-demo" -o "$DIST/mcp-hub" ./cmd/mcp-hub
fi
CGO_ENABLED=0 go build -trimpath -o "$TMP/bin/mock-upstream" ./examples/mock-upstream
CGO_ENABLED=0 go build -trimpath -o "$TMP/bin/smoke-client" ./examples/smoke-client

GEN="$("$DIST/mcp-hub" token generate --name demo --profile default)"
TOKEN="$(printf '%s\n' "$GEN" | sed -n 's/^token: //p')"
HASH_LINE="$(printf '%s\n' "$GEN" | sed -n 's/^token_hash: //p')"
HASH="${HASH_LINE//\"/}"

cat > "$TMP/config.yaml" <<EOF
version: 1
server:
  listen: "127.0.0.1:${HUB_PORT}"
  mcp_path: "/mcp"
auth:
  enabled: true
  tokens:
    - name: demo
      profile: default
      token_hash: "${HASH}"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    collapse:
      enabled: true
      threshold: 10
upstreams:
  - name: mock
    transport: streamable_http
    url: "http://127.0.0.1:${MOCK_PORT}/mcp"
    allow_private: true
    critical: true
    call_timeout: 5s
EOF

"$TMP/bin/mock-upstream" -http "127.0.0.1:${MOCK_PORT}" >"$TMP/mock.log" 2>&1 &
MOCK_PID=$!
"$DIST/mcp-hub" serve --config "$TMP/config.yaml" >"$TMP/hub.log" 2>&1 &
HUB_PID=$!

for i in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:${HUB_PORT}/readyz" >/dev/null 2>&1; then break; fi
  sleep 0.1
done

echo
echo "mcp-hub demo is running (Ctrl+C to stop)"
echo "  MCP endpoint : http://127.0.0.1:${HUB_PORT}/mcp"
echo "  Bearer token : ${TOKEN}"
echo "  healthz      : curl -s http://127.0.0.1:${HUB_PORT}/healthz"
echo "  readyz       : curl -s http://127.0.0.1:${HUB_PORT}/readyz"
echo "  metrics      : curl -s -H 'Authorization: Bearer ${TOKEN}' http://127.0.0.1:${HUB_PORT}/metrics"
echo
echo "MCP client config snippet:"
cat <<JSON
{
  "mcpServers": {
    "mcp-hub-demo": {
      "type": "http",
      "url": "http://127.0.0.1:${HUB_PORT}/mcp",
      "headers": { "Authorization": "Bearer ${TOKEN}" }
    }
  }
}
JSON
echo
echo "Or run the bundled client against it in another terminal:"
echo "  (built helper) smoke-client -url http://127.0.0.1:${HUB_PORT}/mcp -token '${TOKEN}'"
echo
echo "Hub log: tail -f ${TMP}/hub.log (temp files are removed on exit)"
echo
wait "$HUB_PID"
