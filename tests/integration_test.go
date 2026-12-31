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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/router"
	"github.com/0x5c0f/mcp-hub/internal/server"
	"github.com/0x5c0f/mcp-hub/internal/upstream"
)

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r2)
}

func testLogger() *slog.Logger {
	if os.Getenv("DEBUG_TEST_LOG") != "" {
		return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// startMockHTTPUpstream starts a modern stateless Streamable HTTP MCP server.
func startMockHTTPUpstream(t *testing.T, toolCount int, handler func(name string, args map[string]any) (string, error)) (*httptest.Server, *mockUpstreamState) {
	t.Helper()
	st := &mockUpstreamState{}
	s := mcp.NewServer(&mcp.Implementation{Name: "mock-http", Version: "1.0.0"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	if toolCount <= 0 {
		toolCount = 1
	}
	for i := 0; i < toolCount; i++ {
		name := "echo"
		if i > 0 {
			name = fmt.Sprintf("tool_%d", i)
		}
		toolName := name
		s.AddTool(&mcp.Tool{
			Name:        toolName,
			Description: "echo tool " + toolName,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}},"required":[]}`),
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			st.record(toolName, args)
			if handler != nil {
				out, err := handler(toolName, args)
				if err != nil {
					return nil, err
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil
			}
			msg, _ := args["msg"].(string)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + msg}}}, nil
		})
	}
	st.srv = s
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: false})
	hs := httptest.NewServer(h)
	t.Cleanup(hs.Close)
	return hs, st
}

type mockUpstreamState struct {
	mu    sync.Mutex
	calls []string
	srv   *mcp.Server
}

func (m *mockUpstreamState) addEchoTool(name string) {
	m.srv.AddTool(&mcp.Tool{
		Name: name, Description: "added " + name,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "added:" + name}}}, nil
	})
}

func (m *mockUpstreamState) record(name string, args map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, name)
}

func (m *mockUpstreamState) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

type testHub struct {
	srv     *server.Server
	httpSrv *httptest.Server
	loaded  *config.Loaded
	metrics *observability.Metrics
}

func startHub(t *testing.T, yamlCfg string) *testHub {
	t.Helper()
	loaded, err := config.Parse([]byte(yamlCfg))
	if err != nil {
		t.Fatalf("config parse: %v", err)
	}
	logger := testLogger()
	metrics := observability.NewMetrics()
	store := registry.NewStore()
	mgr := upstream.NewManager(logger, metrics, store, "test")
	rt := router.NewRouter(mgr, logger, metrics)
	srv := server.New(loaded, mgr, rt, logger, metrics, "test")
	hs := httptest.NewServer(srv.Handler())
	hub := &testHub{srv: srv, httpSrv: hs, loaded: loaded, metrics: metrics}
	t.Cleanup(func() {
		hs.Close()
		mgr.StopAll(2 * time.Second)
	})
	return hub
}

func (h *testHub) connect(t *testing.T, token string) *mcp.ClientSession {
	sess, _ := h.connectWithHandler(t, token, nil)
	return sess
}

func (h *testHub) connectWithHandler(t *testing.T, token string, onChanged func()) (*mcp.ClientSession, *mcp.Client) {
	t.Helper()
	httpClient := &http.Client{Transport: &bearerTransport{token: token, base: http.DefaultTransport}}
	tr := &mcp.StreamableClientTransport{Endpoint: h.httpSrv.URL + "/mcp", HTTPClient: httpClient}
	opts := &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
	}
	if onChanged != nil {
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) { onChanged() }
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, opts)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := client.Connect(ctx, tr, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, client
}

func testToken(profile string) (token, hash string) {
	tok, h, _ := auth.GenerateToken()
	return tok, "sha256:" + h
}

func TestHTTPUpstreamEndToEnd(t *testing.T) {
	up, st := startMockHTTPUpstream(t, 2, nil)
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
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    call_timeout: 5s
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("expected 2 tools, got %d: %+v", len(res.Tools), names(res.Tools))
	}
	found := false
	for _, tl := range res.Tools {
		if tl.Name == "mock__echo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected mock__echo, got %v", names(res.Tools))
	}
	callRes, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "hi"}})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if callRes.IsError || len(callRes.Content) == 0 {
		t.Fatalf("unexpected result: %+v", callRes)
	}
	txt := callRes.Content[0].(*mcp.TextContent).Text
	if txt != "echo:hi" {
		t.Fatalf("unexpected text %q", txt)
	}
	if st.count() != 1 {
		t.Fatalf("upstream calls = %d", st.count())
	}

	// unknown tool -> -32602
	_, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__nope"})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("expected -32602, got %v", err)
	}
}

func names(ts []*mcp.Tool) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name
	}
	return out
}

func TestCollapseAndCallTool(t *testing.T) {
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
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, up.URL)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("expected collapsed 2 tools, got %d %v", len(res.Tools), names(res.Tools))
	}
	if res.Tools[0].Name != "call_tool" && res.Tools[1].Name != "call_tool" {
		t.Fatalf("expected call_tool present: %v", names(res.Tools))
	}
	// direct call of hidden tool must fail -32602
	_, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "x"}})
	var werr *jsonrpc.Error
	if !errors.As(err, &werr) || werr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("expected -32602 for collapsed direct call, got %v", err)
	}
	// find_tools
	fr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "find_tools", Arguments: map[string]any{"query": "echo"}})
	if err != nil {
		t.Fatalf("find_tools: %v", err)
	}
	if fr.IsError || len(fr.Content) == 0 {
		t.Fatalf("find_tools result: %+v", fr)
	}
	text := fr.Content[0].(*mcp.TextContent).Text
	var parsed struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("find_tools json: %v (%s)", err, text)
	}
	if parsed.Total == 0 || len(parsed.Tools) == 0 {
		t.Fatalf("expected matches in %s", text)
	}
	// call_tool with server+tool
	cr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{
		"server": "mock", "tool": "echo", "arguments": map[string]any{"msg": "via-call"},
	}})
	if err != nil {
		t.Fatalf("call_tool: %v", err)
	}
	if cr.IsError {
		t.Fatalf("call_tool returned error: %+v", cr)
	}
	if got := cr.Content[0].(*mcp.TextContent).Text; got != "echo:via-call" {
		t.Fatalf("call_tool text = %q", got)
	}
	// call_tool with name
	cr2, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{
		"name": "mock__echo", "arguments": map[string]any{"msg": "via-name"},
	}})
	if err != nil || cr2.IsError {
		t.Fatalf("call_tool name: err=%v res=%+v", err, cr2)
	}
	// call_tool unauthorized/unknown -> tool error text fixed
	cr3, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{
		"server": "mock", "tool": "does_not_exist", "arguments": map[string]any{},
	}})
	if err != nil {
		t.Fatalf("call_tool unknown err: %v", err)
	}
	if !cr3.IsError || !strings.Contains(cr3.Content[0].(*mcp.TextContent).Text, "tool not found or not permitted") {
		t.Fatalf("expected fixed error text, got %+v", cr3)
	}
}
