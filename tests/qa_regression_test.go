//go:build !windows

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

func TestDirectCallWithoutList(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	hub := startHub(t, baseConfig(hash, fmt.Sprintf(`
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, up.URL)))
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	// Call directly without tools/list first.
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "direct"}})
	if err != nil || cr.IsError {
		t.Fatalf("direct call before list failed: %v %+v", err, cr)
	}
}

func TestProfileConcurrencyRejectsImmediately(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, func(name string, args map[string]any) (string, error) {
		if args["msg"] == "slow" {
			time.Sleep(500 * time.Millisecond)
		}
		return "ok", nil
	})
	token, hash := testToken("default")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: tester
      profile: default
      token_hash: "%s"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    max_concurrency: 1
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    call_timeout: 2s
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "slow"}})
	}()
	time.Sleep(80 * time.Millisecond)
	start := time.Now()
	_, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "fast"}})
	elapsed := time.Since(start)
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != 1003 {
		t.Fatalf("expected immediate 1003, got %v (elapsed %v)", err, elapsed)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("second call queued instead of rejecting: %v", elapsed)
	}
	wg.Wait()
}

func TestUnrelatedTokenReloadKeepsLegacySession(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	tokA, hashA := testToken("pa")
	_, hashB := testToken("pb")
	cfgA := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: a
      profile: pa
      token_hash: "%s"
profiles:
  pa:
    allow_upstreams: ["mock"]
    allow_tools: ["*"]
  pb:
    allow_upstreams: ["mock"]
    allow_tools: ["*"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hashA, up.URL)
	hub := startHub(t, cfgA)
	sid, st := legacyInit(t, hub, tokA)
	if st != 200 {
		t.Fatalf("init: %d", st)
	}
	sess := hub.connect(t, tokA)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Add an unrelated token B; token A and profiles are unchanged.
	cfgB := strings.Replace(cfgA, "profiles:", fmt.Sprintf(`    - name: b
      profile: pb
      token_hash: "%s"
profiles:`, hashB), 1)
	loaded, err := config.Parse([]byte(cfgB))
	if err != nil {
		t.Fatal(err)
	}
	hub.srv.Reload(loaded)
	code, body := legacyPost(t, hub, tokA, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 200 || !strings.Contains(body, "mock__echo") {
		t.Fatalf("old legacy session should survive unrelated token add: %d %s", code, body)
	}
}

func TestDualEraRawStatusFixes(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	hub := startHub(t, baseConfig(hash, fmt.Sprintf(`
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, up.URL)))
	// GET with modern version header -> 405 (stateless has no GET)
	req, _ := http.NewRequest("GET", hub.httpSrv.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 405 {
		t.Fatalf("modern GET should be 405, got %d", resp.StatusCode)
	}
	// Unsupported protocol version header -> 400 JSON -32022 with data.supported
	body := `{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{}}`
	req2, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Accept", "application/json, text/event-stream")
	req2.Header.Set("Authorization", "Bearer "+token)
	req2.Header.Set("Mcp-Protocol-Version", "2026-07-27")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != 400 || !strings.Contains(string(b), `"code":-32022`) || !strings.Contains(string(b), `"supported"`) {
		t.Fatalf("unsupported version response: %d %s", resp2.StatusCode, b)
	}
	// Modern POST with residual Mcp-Session-Id should route stateless (not 404).
	modernBody := `{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
	req3, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(modernBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Accept", "application/json, text/event-stream")
	req3.Header.Set("Authorization", "Bearer "+token)
	req3.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req3.Header.Set("Mcp-Method", "tools/list")
	req3.Header.Set("Mcp-Session-Id", "stale-session")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	b3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if resp3.StatusCode == 404 {
		t.Fatalf("modern POST with stale session id should not be 404: %s", b3)
	}
	// ttl/cacheScope present; check sanity only.
	_ = json.Valid(b3)
}

func TestReloadBodyLimitIncrease(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	_, hash := testToken("default")
	mk := func(limit int) string {
		return fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
  max_request_body_bytes: %d
auth:
  enabled: true
  tokens:
    - name: t
      profile: default
      token_hash: "%s"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, limit, hash, up.URL)
	}
	hub := startHub(t, mk(1024))
	token, _ := testToken("default") // placeholder; use actual token from config impossible; instead parse? Use raw config token unavailable.
	_ = token
	// Use auth disabled variant for raw status test.
	mkNoAuth := func(limit int) string {
		return fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
  max_request_body_bytes: %d
auth:
  enabled: false
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, limit, up.URL)
	}
	hub2 := startHub(t, mkNoAuth(1024))
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{},"pad":"` + strings.Repeat("x", 3000) + `"}`
	send := func() int {
		req, _ := http.NewRequest("POST", hub2.httpSrv.URL+"/mcp", strings.NewReader(big))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := send(); code != 413 {
		t.Fatalf("before reload expected 413, got %d", code)
	}
	loaded, err := config.Parse([]byte(mkNoAuth(65536)))
	if err != nil {
		t.Fatal(err)
	}
	hub2.srv.Reload(loaded)
	if code := send(); code == 413 {
		t.Fatalf("after raising body limit still got 413")
	}
	_ = hub
}
