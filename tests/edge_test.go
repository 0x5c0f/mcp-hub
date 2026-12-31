//go:build !windows

package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/router"
	"github.com/0x5c0f/mcp-hub/internal/server"
	"github.com/0x5c0f/mcp-hub/internal/upstream"
)

func TestResourcesPromptsUnsupported(t *testing.T) {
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
	_, err := sess.ListResources(ctx, nil)
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeMethodNotFound {
		t.Fatalf("expected -32601 for resources/list, got %v", err)
	}
	_, err = sess.ListPrompts(ctx, nil)
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeMethodNotFound {
		t.Fatalf("expected -32601 for prompts/list, got %v", err)
	}
}

func TestCacheHints(t *testing.T) {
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
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.TTLMs <= 0 || res.CacheScope != "private" {
		t.Fatalf("expected private cache hints, got ttl=%d scope=%q", res.TTLMs, res.CacheScope)
	}
}

func TestReadyzCriticalUpstreams(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	// non-critical unreachable upstream -> ready
	cfg := baseConfig(hash, `
  - name: dead
    transport: streamable_http
    url: "http://127.0.0.1:1/mcp"
    allow_private: true
    call_timeout: 1s
`)
	hub := startHub(t, cfg)
	resp, _ := http.Get(hub.httpSrv.URL + "/readyz")
	if resp.StatusCode != 200 {
		t.Fatalf("non-critical dead upstream should not make hub not ready: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// critical working upstream after prewarm -> ready
	cfg2 := fmt.Sprintf(`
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
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    critical: true
`, hash, up.URL)
	hub2 := startHub(t, cfg2)
	r1, _ := http.Get(hub2.httpSrv.URL + "/readyz")
	if r1.StatusCode != 503 {
		t.Fatalf("critical uninitialized should be 503 before prewarm, got %d", r1.StatusCode)
	}
	r1.Body.Close()
	hub2.srv.Prewarm(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		r2, _ := http.Get(hub2.httpSrv.URL + "/readyz")
		code := r2.StatusCode
		r2.Body.Close()
		if code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("critical upstream never became ready (last %d)", code)
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = token
}

func TestResultTooLarge(t *testing.T) {
	big := strings.Repeat("Z", 2000)
	up, _ := startMockHTTPUpstream(t, 1, func(name string, args map[string]any) (string, error) { return big, nil })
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
    collapse:
      enabled: true
      threshold: 0
tools:
  max_call_result_bytes: 200
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"name": "mock__echo", "arguments": map[string]any{}}})
	if err != nil {
		t.Fatalf("call_tool result too large err=%v", err)
	}
	if !cr.IsError || !strings.Contains(cr.Content[0].(*mcp.TextContent).Text, "result too large") {
		t.Fatalf("expected isError result too large, got %+v", cr)
	}
}

func TestResultTooLargeDirect(t *testing.T) {
	big := strings.Repeat("Z", 2000)
	up, _ := startMockHTTPUpstream(t, 1, func(name string, args map[string]any) (string, error) { return big, nil })
	token, hash := testToken("default")
	cfg := strings.Replace(baseConfig(hash, fmt.Sprintf(`
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, up.URL)), "\nupstreams:", "\ntools:\n  max_call_result_bytes: 200\nupstreams:", 1)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	_, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{}})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != 1005 {
		t.Fatalf("expected 1005, got %v", err)
	}
}

func TestIdleReclaimAndRestart(t *testing.T) {
	dir := t.TempDir()
	pidFile := dir + "/pid"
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
upstreams:
%s`, hash, strings.Replace(stdioYAML(t, "normal", fmt.Sprintf("      HELPER_PID_FILE: %q", pidFile)), "idle_timeout: 5m", "idle_timeout: 200ms", 1))
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	pid1 := readIntFile(t, pidFile)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && pidAlive(pid1) {
		time.Sleep(30 * time.Millisecond)
	}
	if pidAlive(pid1) {
		t.Fatalf("idle process %d not reclaimed", pid1)
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "stdio__echo", Arguments: map[string]any{"msg": "again"}})
	if err != nil || cr.IsError {
		t.Fatalf("call after reclaim: %v %+v", err, cr)
	}
}

func TestStdioSlowStartTimeout(t *testing.T) {
	dir := t.TempDir()
	pidFile := dir + "/pid"
	token, hash := testToken("default")
	up := strings.Replace(stdioYAML(t, "slow", fmt.Sprintf("      HELPER_PID_FILE: %q", pidFile)), "startup_timeout: 3s", "startup_timeout: 300ms", 1)
	cfg := baseConfig(hash, up)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	start := time.Now()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 0 {
		t.Fatalf("expected no tools, got %v", names(res.Tools))
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("slow start should timeout quickly, took %v", time.Since(start))
	}
	pid := readIntFile(t, pidFile)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && pidAlive(pid) {
		time.Sleep(30 * time.Millisecond)
	}
	if pidAlive(pid) {
		t.Fatalf("slow process %d leaked after startup timeout", pid)
	}
}

func TestSSRFUpstreamBlocked(t *testing.T) {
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
upstreams:
  - name: meta
    transport: streamable_http
    url: "http://169.254.169.254/mcp"
    allow_private: true
    startup_timeout: 1s
  - name: local
    transport: streamable_http
    url: "http://127.0.0.1:1/mcp"
    allow_private: false
    startup_timeout: 1s
`, hash)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	start := time.Now()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tools) != 0 {
		t.Fatalf("expected no tools, got %v", names(res.Tools))
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("SSRF targets took too long: %v", time.Since(start))
	}
	_ = config.Duration(0)
}

func TestAlwaysLoadAndCollapseDisabled(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 12, nil)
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
    collapse:
      enabled: true
      threshold: 10
    always_load: ["mock__tool_1"]
  nocollapse:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    collapse:
      enabled: false
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, up.URL)
	// add token for nocollapse
	tok2, hash2 := testToken("nocollapse")
	cfg = strings.Replace(cfg, "profiles:", fmt.Sprintf(`    - name: tester2
      profile: nocollapse
      token_hash: "%s"
profiles:`, hash2), 1)
	hub := startHub(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess := hub.connect(t, token)
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tl := range res.Tools {
		got[tl.Name] = true
	}
	if !got["find_tools"] || !got["call_tool"] || !got["mock__tool_1"] || len(res.Tools) != 3 {
		t.Fatalf("always_load tools = %v", names(res.Tools))
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__tool_1", Arguments: map[string]any{}})
	if err != nil || cr.IsError {
		t.Fatalf("always load direct call: %v %+v", err, cr)
	}
	// nocollapse profile sees all 12 tools, and find_tools is unknown
	sess2 := hub.connect(t, tok2)
	res2, err := sess2.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Tools) != 12 {
		t.Fatalf("nocollapse tools len=%d", len(res2.Tools))
	}
	_, err = sess2.CallTool(ctx, &mcp.CallToolParams{Name: "find_tools"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("find_tools should be unknown when collapsed disabled: %v", err)
	}
}

func TestFindToolsPaginationIntegration(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 12, nil)
	token, hash := testToken("default")
	cfg := strings.Replace(baseConfig(hash, fmt.Sprintf(`
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, up.URL)), "threshold: 10", "threshold: 10\n    max_concurrency: 8", 1)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	fr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "find_tools", Arguments: map[string]any{"limit": 3}})
	if err != nil || fr.IsError {
		t.Fatalf("find: %v %+v", err, fr)
	}
	var page struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Total      int    `json:"total"`
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal([]byte(fr.Content[0].(*mcp.TextContent).Text), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 12 || len(page.Tools) != 3 || page.NextCursor == "" {
		t.Fatalf("page1 total=%d len=%d cursor=%q", page.Total, len(page.Tools), page.NextCursor)
	}
	seen := map[string]bool{}
	for _, tl := range page.Tools {
		seen[tl.Name] = true
	}
	cur := page.NextCursor
	for cur != "" {
		r2, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "find_tools", Arguments: map[string]any{"limit": 3, "cursor": cur}})
		if err != nil || r2.IsError {
			t.Fatalf("find page: %v %+v", err, r2)
		}
		var p2 struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal([]byte(r2.Content[0].(*mcp.TextContent).Text), &p2); err != nil {
			t.Fatal(err)
		}
		for _, tl := range p2.Tools {
			if seen[tl.Name] {
				t.Fatalf("duplicate %s", tl.Name)
			}
			seen[tl.Name] = true
		}
		cur = p2.NextCursor
	}
	if len(seen) != 12 {
		t.Fatalf("saw %d tools", len(seen))
	}
}

func TestLegacySessionTokenBinding(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	tokA, hashA := testToken("default")
	tokB, hashB := testToken("default")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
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
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`
	req, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tokA)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sid := resp.Header.Get("Mcp-Session-Id")
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if sid == "" {
		t.Fatalf("no session id header (status %d)", resp.StatusCode)
	}
	// initialized notification with token A
	nreq, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	nreq.Header.Set("Content-Type", "application/json")
	nreq.Header.Set("Accept", "application/json, text/event-stream")
	nreq.Header.Set("Authorization", "Bearer "+tokA)
	nreq.Header.Set("Mcp-Session-Id", sid)
	nresp, err := http.DefaultClient.Do(nreq)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, nresp.Body)
	nresp.Body.Close()

	// list with token B using A's session -> 403
	lreq, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	lreq.Header.Set("Content-Type", "application/json")
	lreq.Header.Set("Accept", "application/json, text/event-stream")
	lreq.Header.Set("Authorization", "Bearer "+tokB)
	lreq.Header.Set("Mcp-Session-Id", sid)
	lresp, err := http.DefaultClient.Do(lreq)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, lresp.Body)
	lresp.Body.Close()
	if lresp.StatusCode != 403 {
		t.Fatalf("cross-token session should be 403, got %d", lresp.StatusCode)
	}
}

func TestAllowedOriginsAndHTTPStatuses(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
  allowed_origins: ["https://app.example.com"]
  max_request_body_bytes: 1024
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
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, up.URL)
	hub := startHub(t, cfg)
	// unknown path
	r0, _ := http.Get(hub.httpSrv.URL + "/nope")
	if r0.StatusCode != 404 {
		t.Fatalf("unknown path=%d", r0.StatusCode)
	}
	// method not allowed
	r1, _ := http.Get(hub.httpSrv.URL + "/mcp")
	// GET without session goes to stateful handler -> SDK may return 400; but with auth missing -> 401
	// auth is required, so 401 expected
	if r1.StatusCode != 401 {
		t.Fatalf("GET /mcp unauth=%d", r1.StatusCode)
	}
	// PUT /mcp -> 405 before auth
	req, _ := http.NewRequest("PUT", hub.httpSrv.URL+"/mcp", strings.NewReader("{}"))
	r2, _ := http.DefaultClient.Do(req)
	if r2.StatusCode != 405 {
		t.Fatalf("PUT /mcp=%d", r2.StatusCode)
	}
	// allowed origin passes auth layer (not 403)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`
	req3, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(body))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Accept", "application/json, text/event-stream")
	req3.Header.Set("Authorization", "Bearer "+token)
	req3.Header.Set("Origin", "https://app.example.com")
	r3, _ := http.DefaultClient.Do(req3)
	io.Copy(io.Discard, r3.Body)
	r3.Body.Close()
	if r3.StatusCode == 403 {
		t.Fatalf("allowed origin rejected")
	}
	// body too large -> 413
	big := strings.Repeat("x", 4096)
	req4, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{},"pad":"`+big+`"}`))
	req4.Header.Set("Content-Type", "application/json")
	req4.Header.Set("Accept", "application/json, text/event-stream")
	req4.Header.Set("Authorization", "Bearer "+token)
	r4, _ := http.DefaultClient.Do(req4)
	io.Copy(io.Discard, r4.Body)
	r4.Body.Close()
	if r4.StatusCode != 413 {
		t.Fatalf("too large body status=%d", r4.StatusCode)
	}
}

func TestMetricsRequiredNames(t *testing.T) {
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
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "m"}}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", hub.httpSrv.URL+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	text := string(b)
	for _, metric := range []string{
		"mcp_hub_requests_total", "mcp_hub_request_duration_seconds", "mcp_hub_upstream_status",
		"mcp_hub_upstream_errors_total", "mcp_hub_active_processes", "mcp_hub_active_requests",
		"mcp_hub_tools_total", "mcp_hub_circuit_breaker_state",
	} {
		if !strings.Contains(text, metric) {
			t.Errorf("metrics missing %s", metric)
		}
	}
	if strings.Contains(text, token) {
		t.Fatal("token leaked in metrics")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLogsRedactSecrets(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	sb := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(sb, &slog.HandlerOptions{Level: slog.LevelDebug}))
	loaded, err := config.Parse([]byte(baseConfig(hash, fmt.Sprintf(`
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, up.URL))))
	if err != nil {
		t.Fatal(err)
	}
	metrics := observability.NewMetrics()
	store := registry.NewStore()
	mgr := upstream.NewManager(logger, metrics, store, "test")
	rt := router.NewRouter(mgr, logger, metrics)
	srv := server.New(loaded, mgr, rt, logger, metrics, "test")
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { hs.Close(); mgr.StopAll(2 * time.Second) })
	hub := &testHub{srv: srv, httpSrv: hs, loaded: loaded}
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	secretArg := "SUPER_SECRET_ARG_VALUE"
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": secretArg}}); err != nil {
		t.Fatal(err)
	}
	logs := sb.String()
	if strings.Contains(logs, token) || strings.Contains(logs, hash) || strings.Contains(logs, secretArg) {
		t.Fatalf("secret leaked in logs:\n%s", logs)
	}
}
