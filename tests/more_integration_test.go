//go:build !windows

package tests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/config"
)

func stdioYAML(t *testing.T, mode string, extraEnv string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`
  - name: stdio
    transport: stdio
    command: %q
    args: ["-test.run=TestHelperProcess", "--"]
    env:
      GO_WANT_STDIO_HELPER: "1"
      HELPER_MODE: %q
%s
    call_timeout: 6s
    startup_timeout: 3s
    idle_timeout: 5m
`, exe, mode, extraEnv)
}

func baseConfig(hash string, upstreams string) string {
	return fmt.Sprintf(`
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
upstreams:
%s`, hash, upstreams)
}

func TestStdioUpstreamEndToEnd(t *testing.T) {
	token, hash := testToken("default")
	cfg := baseConfig(hash, stdioYAML(t, "normal", ""))
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != "stdio__echo" {
		t.Fatalf("tools = %v", names(res.Tools))
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "stdio__echo", Arguments: map[string]any{"msg": "yo"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if cr.IsError || cr.Content[0].(*mcp.TextContent).Text != "stdio:yo" {
		t.Fatalf("result = %+v", cr)
	}
}

func TestStdioDirtyStdoutAndCrash(t *testing.T) {
	token, hash := testToken("default")
	for _, mode := range []string{"dirty", "crash"} {
		t.Run(mode, func(t *testing.T) {
			cfg := baseConfig(hash, stdioYAML(t, mode, ""))
			hub := startHub(t, cfg)
			sess := hub.connect(t, token)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			res, err := sess.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("list tools should succeed with empty list, got %v", err)
			}
			if len(res.Tools) != 0 {
				t.Fatalf("expected no tools, got %v", names(res.Tools))
			}
		})
	}
}

func TestStdioProcessGroupCleanup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	childPidFile := filepath.Join(dir, "childpid")
	token, hash := testToken("default")
	extra := fmt.Sprintf("      HELPER_PID_FILE: %q\n      HELPER_CHILD_PID_FILE: %q", pidFile, childPidFile)
	cfg := baseConfig(hash, stdioYAML(t, "grandchild", extra))
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatalf("list: %v", err)
	}
	pid := readIntFile(t, pidFile)
	childPid := readIntFile(t, childPidFile)
	_ = sess.Close()
	hub.srv.Shutdown(context.Background(), 2*time.Second)
	// both should be gone shortly after shutdown
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !pidAlive(pid) && !pidAlive(childPid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("process group leaked: helper(%d) alive=%v child(%d) alive=%v", pid, pidAlive(pid), childPid, pidAlive(childPid))
}

func readIntFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) > 0 {
			n := 0
			_, err := fmt.Sscanf(string(b), "%d", &n)
			if err == nil && n > 0 {
				return n
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s not written", path)
	return 0
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil
}

func TestLegacyDownstreamClient(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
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
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, up.URL)
	hub := startHub(t, cfg)
	httpClient := &http.Client{Transport: &bearerTransport{token: token, base: http.DefaultTransport}}
	tr := &mcp.StreamableClientTransport{Endpoint: hub.httpSrv.URL + "/mcp", HTTPClient: httpClient}
	client := mcp.NewClient(&mcp.Implementation{Name: "legacy-client", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := client.Connect(ctx, tr, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatalf("legacy connect: %v", err)
	}
	defer sess.Close()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("legacy list: %v", err)
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != "mock__echo" {
		t.Fatalf("legacy tools = %v", names(res.Tools))
	}
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "old"}})
	if err != nil || cr.IsError {
		t.Fatalf("legacy call: %v %+v", err, cr)
	}
}

func TestLegacyStatefulUpstreamAndSSEUpstream(t *testing.T) {
	makeServer := func() *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "mock-legacy", Version: "1"}, &mcp.ServerOptions{
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
			Logger:       testLogger(),
		})
		s.AddTool(&mcp.Tool{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`)},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args map[string]any
				_ = json.Unmarshal(req.Params.Arguments, &args)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("legacy:%v", args["msg"])}}}, nil
			})
		return s
	}
	// stateful streamable HTTP upstream
	stSrv := mcp.NewServer(&mcp.Implementation{Name: "mock-legacy", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}, Logger: testLogger(),
	})
	stSrv.AddTool(&mcp.Tool{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`)},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("legacy:%v", args["msg"])}}}, nil
		})
	httpUp := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return stSrv }, &mcp.StreamableHTTPOptions{Stateless: false, JSONResponse: true}))
	t.Cleanup(httpUp.Close)

	// SSE upstream
	sseSrv := makeServer()
	sseUp := httptest.NewServer(mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return sseSrv }, nil))
	t.Cleanup(sseUp.Close)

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
  - name: legacyhttp
    transport: streamable_http
    url: "%s"
    allow_private: true
  - name: legacyup
    transport: sse
    url: "%s"
    allow_private: true
`, hash, httpUp.URL, sseUp.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	got := map[string]bool{}
	for _, tl := range res.Tools {
		got[tl.Name] = true
	}
	if !got["legacyhttp__echo"] || !got["legacyup__echo"] {
		t.Fatalf("tools = %v", names(res.Tools))
	}
	for _, n := range []string{"legacyhttp__echo", "legacyup__echo"} {
		cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: n, Arguments: map[string]any{"msg": "x"}})
		if err != nil || cr.IsError {
			t.Fatalf("call %s: %v %+v", n, err, cr)
		}
	}
}

func TestAuthOriginAndMetrics(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	validTok, validHash := testToken("default")
	disabledTok, disabledHash := testToken("default")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: valid
      profile: default
      token_hash: "%s"
    - name: disabled
      profile: default
      token_hash: "%s"
      disabled: true
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, validHash, disabledHash, up.URL)
	hub := startHub(t, cfg)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`
	do := func(token, origin, host string) *http.Response {
		req, err := http.NewRequest(http.MethodPost, hub.httpSrv.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if host != "" {
			req.Host = host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	for _, tok := range []string{"", "bogus", disabledTok} {
		resp := do(tok, "", "")
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 401 {
			t.Fatalf("token %q status=%d body=%s", tok, resp.StatusCode, b)
		}
		if strings.TrimSpace(string(b)) != `{"error":"unauthorized"}` {
			t.Fatalf("unexpected 401 body: %s", b)
		}
	}
	if resp := do(validTok, "https://evil.example", ""); resp.StatusCode != 403 {
		t.Fatalf("evil origin status=%d", resp.StatusCode)
	}
	if resp := do(validTok, "null", ""); resp.StatusCode != 403 {
		t.Fatalf("null origin status=%d", resp.StatusCode)
	}
	if resp := do(validTok, "", "evil.example"); resp.StatusCode != 403 {
		t.Fatalf("evil host status=%d", resp.StatusCode)
	}
	// same-origin allowed (not 403; may be 400 due to protocol body)
	if resp := do(validTok, hub.httpSrv.URL, ""); resp.StatusCode == 403 {
		t.Fatalf("same-origin unexpectedly forbidden")
	}
	// health unauth, metrics requires auth
	hresp, _ := http.Get(hub.httpSrv.URL + "/healthz")
	if hresp.StatusCode != 200 {
		t.Fatalf("healthz status=%d", hresp.StatusCode)
	}
	mresp, _ := http.Get(hub.httpSrv.URL + "/metrics")
	if mresp.StatusCode != 401 {
		t.Fatalf("metrics unauth status=%d", mresp.StatusCode)
	}
	mreq, _ := http.NewRequest("GET", hub.httpSrv.URL+"/metrics", nil)
	mreq.Header.Set("Authorization", "Bearer "+validTok)
	mresp2, _ := http.DefaultClient.Do(mreq)
	if mresp2.StatusCode != 200 {
		t.Fatalf("metrics auth status=%d", mresp2.StatusCode)
	}
}

func TestProfileIsolation(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 2, nil)
	tokA, hashA := testToken("profilea")
	tokB, hashB := testToken("profileb")
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: tokena
      profile: profilea
      token_hash: "%s"
    - name: tokenb
      profile: profileb
      token_hash: "%s"
profiles:
  profilea:
    allow_upstreams: ["mock"]
    allow_tools: ["mock__echo"]
    collapse:
      enabled: true
      threshold: 0
  profileb:
    allow_upstreams: ["mock"]
    allow_tools: ["mock__tool_1"]
    collapse:
      enabled: false
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hashA, hashB, up.URL)
	hub := startHub(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sessA := hub.connect(t, tokA)
	resA, err := sessA.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("A list: %v", err)
	}
	if len(resA.Tools) != 2 { // collapsed: find_tools + call_tool
		t.Fatalf("A collapsed tools = %v", names(resA.Tools))
	}
	// find_tools search for hidden tool
	fr, err := sessA.CallTool(ctx, &mcp.CallToolParams{Name: "find_tools", Arguments: map[string]any{"query": "tool_1"}})
	if err != nil {
		t.Fatalf("A find: %v", err)
	}
	if fr.IsError {
		t.Fatalf("A find error: %+v", fr)
	}
	_ = fr
	// call hidden directly -> unknown
	_, err = sessA.CallTool(ctx, &mcp.CallToolParams{Name: "mock__tool_1"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("A hidden call err=%v", err)
	}
	// call_tool forbidden target -> tool not found or not permitted
	cr, err := sessA.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"server": "mock", "tool": "tool_1"}})
	if err != nil {
		t.Fatalf("A call_tool: %v", err)
	}
	if !cr.IsError {
		t.Fatalf("A call_tool forbidden should be isError: %+v", cr)
	}
	// profile B direct tool visible
	sessB := hub.connect(t, tokB)
	resB, err := sessB.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("B list: %v", err)
	}
	if len(resB.Tools) != 1 || resB.Tools[0].Name != "mock__tool_1" {
		t.Fatalf("B tools = %v", names(resB.Tools))
	}
	_, err = sessB.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo"})
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("B forbidden call err=%v", err)
	}
}

func TestSchemaValidationAndUpstreamErrors(t *testing.T) {
	up, st := startMockHTTPUpstream(t, 1, nil)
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
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    call_timeout: 300ms
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	// schema mismatch: msg must be string
	_, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": 123}})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("expected -32602 schema error, got %v", err)
	}
	if st.count() != 0 {
		t.Fatalf("upstream should not have been called")
	}
}

func TestUpstreamTimeoutAndRPCError(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, func(name string, args map[string]any) (string, error) {
		if args["msg"] == "sleep" {
			time.Sleep(2 * time.Second)
		}
		if args["msg"] == "rpcerror" {
			return "", &jsonrpc.Error{Code: -32000, Message: "upstream boom"}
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
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    call_timeout: 300ms
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	_, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "sleep"}})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != 1010 {
		t.Fatalf("expected 1010 timeout, got %v", err)
	}
	_, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "rpcerror"}})
	if !errors.As(err, &werr) || werr.Code != 1011 {
		t.Fatalf("expected 1011 rpc error, got %v", err)
	}
}

func TestHotReloadRevokesTokenAndUpdatesTools(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	exe, _ := os.Executable()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	extra := fmt.Sprintf("      HELPER_PID_FILE: %q", pidFile)
	stdioCfg := stdioYAML(t, "normal", extra)
	tok1, hash1 := testToken("default")
	tok2, hash2 := testToken("default")
	cfg1 := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: token1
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
%s`, hash1, up.URL, stdioCfg)
	_ = exe
	hub := startHub(t, cfg1)
	sess := hub.connect(t, tok1)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil || len(res.Tools) != 2 {
		t.Fatalf("initial list err=%v n=%d", err, len(res.Tools))
	}
	// reload same config: process must be reused (same pid file)
	loadedSame, err := config.Parse([]byte(cfg1))
	if err != nil {
		t.Fatal(err)
	}
	hub.srv.Reload(loadedSame)
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatalf("list after reload: %v", err)
	}
	pid1 := readIntFile(t, pidFile)
	if !pidAlive(pid1) {
		t.Fatalf("stdio process pid %d not alive", pid1)
	}
	// reload with token1 removed, token2 added, stdio upstream removed
	cfg2 := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: token2
      profile: default
      token_hash: "%s"
profiles:
  default:
    allow_upstreams: ["mock"]
    allow_tools: ["mock__echo"]
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash2, up.URL)
	loaded2, err := config.Parse([]byte(cfg2))
	if err != nil {
		t.Fatal(err)
	}
	hub.srv.Reload(loaded2)
	// old token should now get 401 on new request
	req, _ := http.NewRequest("POST", hub.httpSrv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tok1)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("revoked token status=%d", resp.StatusCode)
	}
	// New token should work; old session connection may still use old auth? New session.
	sess2 := hub.connect(t, tok2)
	res2, err := sess2.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("new token list: %v", err)
	}
	if len(res2.Tools) != 1 || res2.Tools[0].Name != "mock__echo" {
		t.Fatalf("new tools = %v", names(res2.Tools))
	}
	// stdio process should be stopped (old upstream removed)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && pidAlive(pid1) {
		time.Sleep(50 * time.Millisecond)
	}
	if pidAlive(pid1) {
		t.Fatalf("removed upstream process %d still alive", pid1)
	}
}

func init() { _ = logSink{} }

type logSink struct{}

func (logSink) Write(p []byte) (int, error) { return len(p), nil }

var _ = slog.Default
var _ = config.Duration(0)
var _ = auth.HashToken
