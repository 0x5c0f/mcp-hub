//go:build !windows

package tests

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

func legacyInit(t *testing.T, hub *testHub, token string) (sid string, status int) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`
	req, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sid = resp.Header.Get("Mcp-Session-Id")
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || sid == "" {
		return sid, resp.StatusCode
	}
	nreq, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	nreq.Header.Set("Content-Type", "application/json")
	nreq.Header.Set("Accept", "application/json, text/event-stream")
	nreq.Header.Set("Authorization", "Bearer "+token)
	nreq.Header.Set("Mcp-Session-Id", sid)
	nresp, err := http.DefaultClient.Do(nreq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, nresp.Body)
	nresp.Body.Close()
	return sid, resp.StatusCode
}

func legacyPost(t *testing.T, hub *testHub, token, sid, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// SEC-1 regression: legacy stateful sessions must not survive auth/profile reload.
func TestLegacySessionInvalidatedOnProfileReload(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 2, nil)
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
    - name: b
      profile: pb
      token_hash: "%s"
profiles:
  pa:
    allow_upstreams: ["mock"]
    allow_tools: ["mock__echo"]
  pb:
    allow_upstreams: ["mock"]
    allow_tools: ["mock__tool_1"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hashA, hashB, up.URL)
	hub := startHub(t, cfgA)
	sid, st := legacyInit(t, hub, tokA)
	if st != 200 || sid == "" {
		t.Fatalf("legacy init failed status=%d sid=%q", st, sid)
	}
	code, body := legacyPost(t, hub, tokA, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 200 || !strings.Contains(body, "mock__echo") || strings.Contains(body, "mock__tool_1") {
		t.Fatalf("initial legacy list code=%d body=%s", code, body)
	}
	// Use fresh session to force discovery before reload.
	// Reload: token 'a' rebound from pa to pb.
	cfgB := strings.Replace(cfgA, "    - name: a\n      profile: pa", "    - name: a\n      profile: pb", 1)
	loaded, err := config.Parse([]byte(cfgB))
	if err != nil {
		t.Fatalf("parse reload: %v", err)
	}
	hub.srv.Reload(loaded)
	// Old session must be rejected (404 session not found) even with same token.
	code, body = legacyPost(t, hub, tokA, sid, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if code != 404 {
		t.Fatalf("old legacy session should be invalidated after profile reload: code=%d body=%s", code, body)
	}
	// New legacy session with token a gets pb permissions.
	sid2, st := legacyInit(t, hub, tokA)
	if st != 200 || sid2 == "" {
		t.Fatalf("new legacy init failed: %d", st)
	}
	code, body = legacyPost(t, hub, tokA, sid2, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	if code != 200 || !strings.Contains(body, "mock__tool_1") || strings.Contains(body, "mock__echo") {
		t.Fatalf("new session should see pb tools only: code=%d body=%s", code, body)
	}
}

// SEC-1 regression: tightening deny_tools in a profile also invalidates old sessions.
func TestLegacySessionInvalidatedOnDenyReload(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	tokA, hashA := testToken("pa")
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
    allow_tools: ["mock__*"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hashA, up.URL)
	hub := startHub(t, cfgA)
	if _, err := hub.connect(t, tokA).ListTools(context.Background(), nil); err != nil {
		t.Logf("warmup list: %v", err) // token A has no session options here; ignore
	}
	sid, st := legacyInit(t, hub, tokA)
	if st != 200 {
		t.Fatalf("legacy init: %d", st)
	}
	// Need tools discovered: create a fresh session and list to trigger discovery.
	sess := hub.connect(t, tokA)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil || len(res.Tools) != 1 {
		t.Fatalf("initial list err=%v n=%d", err, len(res.Tools))
	}
	// Reload with deny_tools added.
	cfgB := strings.Replace(cfgA, "    allow_tools: [\"mock__*\"]", "    allow_tools: [\"mock__*\"]\n    deny_tools: [\"mock__echo\"]", 1)
	loaded, err := config.Parse([]byte(cfgB))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	hub.srv.Reload(loaded)
	code, body := legacyPost(t, hub, tokA, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if code != 404 {
		t.Fatalf("old session should be invalidated after deny_tools change: %d %s", code, body)
	}
	// New session sees no tools.
	sid2, st := legacyInit(t, hub, tokA)
	if st != 200 {
		t.Fatalf("re-init: %d", st)
	}
	code, body = legacyPost(t, hub, tokA, sid2, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if code != 200 || strings.Contains(body, "mock__echo") {
		t.Fatalf("denied tool still visible in new session: %d %s", code, body)
	}
}

// SEC-3 regression: long-lived GET SSE streams must not consume POST concurrency.
func TestGetSSEStreamsDoNotBlockPostConcurrency(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	tokA, hashA := testToken("default")
	_, hashB := testToken("default")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
  max_concurrent_requests: 2
auth:
  enabled: true
  tokens:
    - name: a
      profile: default
      token_hash: "%s"
    - name: b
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
`, hashA, hashB, up.URL)
	hub := startHub(t, cfg)
	sid, st := legacyInit(t, hub, tokA)
	if st != 200 || sid == "" {
		t.Fatalf("init: %d", st)
	}
	// Open two long-lived GET SSE streams with token A.
	var cancels []context.CancelFunc
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancels = append(cancels, cancel)
		req, _ := http.NewRequestWithContext(ctx, "GET", hub.httpSrv.URL+"/mcp", nil)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+tokA)
		req.Header.Set("Mcp-Session-Id", sid)
		done := make(chan struct{})
		go func() {
			defer close(done)
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
		// Wait briefly for headers to be accepted; even if Do is still blocked
		// reading headers, the server handler has been entered and holds its cap.
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		}
	}
	// Token B POST tools/list must not get 429 despite the two GET streams.
	body := `{"jsonrpc":"2.0","id":10,"method":"tools/list"}`
	req, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tokA)
	req.Header.Set("Mcp-Session-Id", sid)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "mock__echo") {
		t.Fatalf("POST blocked by GET streams: status=%d body=%s", resp.StatusCode, b)
	}
	for _, c := range cancels {
		c()
	}
}
