package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/registry"
)

func (s *Server) initMCPHandlers() {
	loaded := s.cfg.Load()
	vals := loaded.Vals
	getServer := func(r *http.Request) *mcp.Server {
		prof := auth.ProfileFromContext(r.Context())
		s.mu.Lock()
		ps := s.profiles[prof]
		if ps == nil && prof == "" {
			ps = s.profiles["default"]
		}
		s.mu.Unlock()
		if ps == nil {
			return nil
		}
		return ps.srv
	}
	commonLogger := s.sdkLog
	s.stateless.Store(mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 false,
		Logger:                       commonLogger,
		MaxRequestBodyBytes:          1 << 60, // enforced by dualHandler using current config
		DisableLocalhostProtection:   false,
		PropagateRequestCancellation: true,
		StreamKeepAlive:              15 * time.Second,
	}))
	s.stateful.Store(mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless:                  false,
		JSONResponse:               false,
		Logger:                     commonLogger,
		MaxRequestBodyBytes:        1 << 60, // enforced by dualHandler using current config
		SessionTimeout:             vals.SessionTimeout,
		DisableLocalhostProtection: false,
	}))
}

func (s *Server) acquireStreamSlot(w http.ResponseWriter) (release func(), ok bool) {
	select {
	case s.sseSem <- struct{}{}:
		return func() { <-s.sseSem }, true
	default:
		w.Header().Set("Retry-After", "1")
		writeJSONRPCError(w, http.StatusTooManyRequests, nil, 1003, "rate or concurrency limit exceeded", map[string]any{"reason": "limit_sse_streams"})
		return nil, false
	}
}

func (s *Server) acquirePostSlot(w http.ResponseWriter) (release func(), ok bool) {
	s.semMu.Lock()
	sem := s.sem
	s.semMu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		w.Header().Set("Retry-After", "1")
		writeJSONRPCError(w, http.StatusTooManyRequests, nil, 1003, "rate or concurrency limit exceeded", map[string]any{"reason": "limit_concurrency"})
		return nil, false
	}
}

func (s *Server) dualHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loaded := s.cfg.Load()
		switch r.Method {
		case http.MethodGet, http.MethodDelete:
			if hv := r.Header.Get("Mcp-Protocol-Version"); hv != "" && !isSupportedProtocolVersion(hv) {
				writeJSONRPCError(w, http.StatusBadRequest, nil, -32022, "Unsupported protocol version", map[string]any{"supported": supportedProtocolVersions, "requested": hv})
				return
			}
			release, ok := s.acquireStreamSlot(w)
			if !ok {
				return
			}
			defer release()
			if versionAtLeast(r.Header.Get("Mcp-Protocol-Version"), "2026-07-28") {
				// 2026-07-28 has no GET/DELETE endpoint: stateless handler returns 405.
				s.stateless.Load().ServeHTTP(w, r)
				return
			}
			s.stateful.Load().ServeHTTP(w, r)
			return
		case http.MethodPost:
		default:
			w.Header().Set("Allow", "GET, POST, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		postRelease, ok := s.acquirePostSlot(w)
		if !ok {
			return
		}
		defer func() {
			if postRelease != nil {
				postRelease()
			}
		}()
		limit := loaded.Vals.MaxRequestBodyBytes
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) || int64(len(body)) > limit {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))

		probe := probeBody(body)
		hdrVer := r.Header.Get("Mcp-Protocol-Version")
		if hdrVer != "" && !isSupportedProtocolVersion(hdrVer) {
			var id any
			if len(probe.ID) > 0 {
				id = probe.ID
			}
			writeJSONRPCError(w, http.StatusBadRequest, id, -32022, "Unsupported protocol version", map[string]any{"supported": supportedProtocolVersions, "requested": hdrVer})
			return
		}
		isStream := probe.Method == "subscriptions/listen" && versionAtLeast(probe.MetaVersion, "2026-07-28")
		if isStream {
			// Long-lived stream: release the POST slot and take an SSE stream slot.
			postRelease()
			postRelease = nil
			streamRelease, ok := s.acquireStreamSlot(w)
			if !ok {
				return
			}
			defer streamRelease()
		}

		if versionAtLeast(hdrVer, "2026-07-28") || probe.isModern() {
			// Modern stateless requests ignore any residual Mcp-Session-Id.
			s.stateless.Load().ServeHTTP(w, r)
			return
		}
		s.stateful.Load().ServeHTTP(w, r)
	})
}

var supportedProtocolVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

func isSupportedProtocolVersion(v string) bool {
	for _, s := range supportedProtocolVersions {
		if v == s {
			return true
		}
	}
	return false
}

type bodyProbe struct {
	Method      string
	MetaVersion string
	ID          json.RawMessage
}

func (p bodyProbe) isModern() bool {
	if p.Method == "server/discover" {
		return true
	}
	return versionAtLeast(p.MetaVersion, "2026-07-28")
}

func probeBody(body []byte) bodyProbe {
	var probe struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &probe)
	bp := bodyProbe{Method: probe.Method, ID: probe.ID}
	if probe.Params.Meta != nil {
		if v, ok := probe.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string); ok {
			bp.MetaVersion = v
		}
	}
	return bp
}

func versionAtLeast(v, min string) bool {
	v = strings.TrimSpace(v)
	if len(v) != 10 {
		return false
	}
	return v >= min
}

func writeJSONRPCError(w http.ResponseWriter, status int, id any, code int64, msg string, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	}
	if data != nil {
		resp["error"].(map[string]any)["data"] = data
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func classifyError(err error) string {
	var je *jsonrpc.Error
	if errors.As(err, &je) {
		return "jerr_" + itoa(je.Code)
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "error"
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// ---- tool definitions ----

func exposedTool(d registry.ToolDef) *mcp.Tool {
	t := &mcp.Tool{
		Name:        d.ExposedName,
		Description: d.Description,
		InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
	}
	if d.Original != nil {
		if b, err := registry.SchemaBytes(d.Original.InputSchema); err == nil && len(b) > 0 {
			t.InputSchema = json.RawMessage(b)
		}
		if d.Original.OutputSchema != nil {
			if b, err := registry.SchemaBytes(d.Original.OutputSchema); err == nil && len(b) > 0 {
				t.OutputSchema = json.RawMessage(b)
			}
		}
		t.Annotations = d.Original.Annotations
		t.Title = d.Original.Title
		t.Icons = d.Original.Icons
	}
	return t
}

func findToolsTool(defaultLimit, maxLimit int) *mcp.Tool {
	schema := fmt.Sprintf(`{"type":"object","properties":{"query":{"type":"string","description":"Words describing what you want to do, or a tool name. Empty lists all visible tools."},"server":{"type":"string","description":"Only tools from this server."},"limit":{"type":"integer","minimum":1,"maximum":%d,"default":%d,"description":"Number of matches to return with full definition (Top-K)."},"cursor":{"type":"string","description":"Opaque pagination cursor from a previous find_tools result."}}}`, maxLimit, defaultLimit)
	return &mcp.Tool{
		Name:         "find_tools",
		Description:  "Search the tools available to this client (named <server>__<tool>). Returns matching tools with their full description and inputSchema. Use call_tool with a returned name to run one. An empty query lists every tool.",
		InputSchema:  json.RawMessage(schema),
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"tools":{"type":"array","items":{"type":"object"}},"total":{"type":"integer"},"nextCursor":{"type":"string"},"suggestions":{"type":"array","items":{"type":"object"}}},"required":["tools","total"]}`),
	}
}

func callToolsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:        "call_tool",
		Description: "Run a tool by its server and tool name (or by its full <server>__<tool> name). The arguments object is passed to the tool unchanged and must match the tool's inputSchema.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"server":{"type":"string","description":"Upstream server name (as shown by find_tools)."},"tool":{"type":"string","description":"The upstream tool name (or the full <server>__<tool> exposed name)."},"name":{"type":"string","description":"Alias: full <server>__<tool> exposed name. Do not combine with server/tool."},"arguments":{"type":"object","description":"The tool's arguments, matching its inputSchema (omit or {} for no arguments)."}}}`),
	}
}
