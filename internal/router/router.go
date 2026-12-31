// Package router implements the final tool call path, permission re-check,
// argument validation, profile limits and error mapping.
package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/discovery"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/profile"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/transport"
	"github.com/0x5c0f/mcp-hub/internal/upstream"
)

// Application error codes (outside the JSON-RPC reserved range).
const (
	CodeAuthRequired     = 1001
	CodeForbidden        = 1002
	CodeRateLimited      = 1003
	CodeUpstreamDown     = 1004
	CodeResultTooLarge   = 1005
	CodeProcessLimit     = 1006
	CodeUnsupportedCap   = 1007
	CodeRequestTimeout   = 1010
	CodeUpstreamProtocol = 1011
	CodeNotReady         = 1012
)

type AppError struct {
	Code       int64
	Message    string
	Reason     string
	RetryAfter int
}

func (e *AppError) Error() string { return e.Message }

func appErr(code int64, msg, reason string) *AppError {
	return &AppError{Code: code, Message: msg, Reason: reason}
}

func toRPCError(e *AppError) error {
	data := map[string]any{"reason": e.Reason}
	if e.RetryAfter > 0 {
		data["retry_after_seconds"] = e.RetryAfter
	}
	b, _ := json.Marshal(data)
	return &jsonrpc.Error{Code: e.Code, Message: e.Message, Data: b}
}

func rpcInvalidParams(msg string) error {
	return rpcInvalidParamsReason(msg, "invalid_params")
}

func rpcInvalidParamsReason(msg, reason string) error {
	b, _ := json.Marshal(map[string]any{"reason": reason})
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: msg, Data: b}
}

type profileLimiter struct {
	sem      chan struct{}
	maxConc  int
	limitRPM int
	mu       sync.Mutex
	winStart time.Time
	winCount int
}

// Router dispatches downstream MCP tool calls.
type Router struct {
	mgr     *upstream.Manager
	store   *registry.Store
	logger  *slog.Logger
	metrics *observability.Metrics

	limMu    sync.Mutex
	limiters map[string]*profileLimiter

	valMu      sync.Mutex
	validators map[string]*validatorEntry
}

type validatorEntry struct {
	resolved *jsonschema.Resolved
	skip     bool
}

func NewRouter(mgr *upstream.Manager, logger *slog.Logger, metrics *observability.Metrics) *Router {
	r := &Router{
		mgr:        mgr,
		logger:     logger,
		metrics:    metrics,
		limiters:   map[string]*profileLimiter{},
		validators: map[string]*validatorEntry{},
	}
	return r
}

func (r *Router) loggerFor(ctx context.Context) *slog.Logger {
	return observability.LoggerFromContext(ctx, r.logger)
}

// UpdateConfig refreshes per-profile limiters from a new snapshot.
func (r *Router) UpdateConfig(loaded *config.Loaded) {
	lim := map[string]*profileLimiter{}
	for name, p := range loaded.Profiles {
		pl := &profileLimiter{maxConc: p.MaxConcurrency, limitRPM: p.RequestsPerMinute}
		if p.MaxConcurrency > 0 {
			pl.sem = make(chan struct{}, p.MaxConcurrency)
		}
		lim[name] = pl
	}
	r.limMu.Lock()
	r.limiters = lim
	r.limMu.Unlock()
}

func (r *Router) limiterFor(profileName string) *profileLimiter {
	r.limMu.Lock()
	defer r.limMu.Unlock()
	l := r.limiters[profileName]
	if l == nil {
		l = &profileLimiter{maxConc: 8, sem: make(chan struct{}, 8)}
		r.limiters[profileName] = l
	}
	return l
}

func (l *profileLimiter) acquire(ctx context.Context) (release func(), retryAfter int, ok bool) {
	if err := ctx.Err(); err != nil {
		return nil, 0, false
	}
	if l.sem != nil {
		// Reject immediately when the profile concurrency limit is full.
		select {
		case l.sem <- struct{}{}:
		default:
			return nil, 1, false
		}
	}
	release = func() {
		if l.sem != nil {
			<-l.sem
		}
	}
	if l.limitRPM > 0 {
		l.mu.Lock()
		now := time.Now()
		if l.winStart.IsZero() || now.Sub(l.winStart) >= time.Minute {
			l.winStart = now
			l.winCount = 0
		}
		if l.winCount >= l.limitRPM {
			wait := int(math.Ceil(time.Minute.Seconds() - now.Sub(l.winStart).Seconds()))
			l.mu.Unlock()
			release()
			if wait < 1 {
				wait = 1
			}
			return nil, wait, false
		}
		l.winCount++
		l.mu.Unlock()
	}
	return release, 0, true
}

// Call handles a tools/call request for the authenticated profile in ctx.
func (r *Router) Call(ctx context.Context, exposedName string, rawArgs json.RawMessage) (*mcp.CallToolResult, error) {
	loaded := auth.LoadedFromContext(ctx)
	if loaded == nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "internal error"}
	}
	profileName := auth.ProfileFromContext(ctx)
	prof := loaded.Profiles[profileName]
	if prof == nil {
		return nil, rpcInvalidParams("unknown tool")
	}
	view := r.mgr.View()
	ev := profile.Evaluate(prof, view, loaded)

	switch exposedName {
	case "find_tools":
		if !ev.Collapsed {
			return nil, rpcInvalidParamsReason(unknownToolMsg(exposedName), "unknown_tool")
		}
		return r.handleFind(ctx, profileName, ev, view, loaded, rawArgs)
	case "call_tool":
		if !ev.Collapsed {
			return nil, rpcInvalidParamsReason(unknownToolMsg(exposedName), "unknown_tool")
		}
		return r.handleCallTool(ctx, profileName, ev, view, loaded, rawArgs)
	}

	def, ok := ev.VisibleByExposed[exposedName]
	if !ok {
		// Trigger lazy discovery for tools/call before tools/list was called.
		r.mgr.EnsureAllForProfile(ctx, profileName)
		view = r.mgr.View()
		ev = profile.Evaluate(prof, view, loaded)
		def, ok = ev.VisibleByExposed[exposedName]
	}
	if !ok {
		r.logToolEvent(ctx, profileName, "", exposedName, "denied", "unknown_tool")
		return nil, rpcInvalidParamsReason(unknownToolMsg(exposedName), "unknown_tool")
	}
	if !ev.IsDirect(def.Key) {
		r.logToolEvent(ctx, profileName, def.Key.Upstream, exposedName, "denied", "collapsed_hidden")
		return nil, rpcInvalidParamsReason(unknownToolMsg(exposedName), "unknown_tool")
	}
	res, ae := r.invoke(ctx, profileName, ev, def, rawArgs)
	if ae != nil {
		r.logToolEvent(ctx, profileName, def.Key.Upstream, exposedName, "error", ae.Reason)
		if ae.Code == -1 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, context.Canceled
		}
		if ae.Code == 0 {
			return nil, rpcInvalidParamsReason(ae.Message, ae.Reason)
		}
		return nil, toRPCError(ae)
	}
	return res, nil
}

func unknownToolMsg(name string) string {
	if len(name) > 128 {
		name = name[:128]
	}
	// keep message printable; name comes from client, use %q escaping
	return fmt.Sprintf("unknown tool %q", name)
}

func (r *Router) logToolEvent(ctx context.Context, profile, up, tool, result, reason string) {
	fields := []any{"profile", profile, "upstream", up, "tool", tool, "result", result, "reason", reason}
	if log := r.loggerFor(ctx); log != nil {
		log.Warn("tool call", fields...)
	}
}

// invoke performs schema validation, limits and the upstream call.
func (r *Router) invoke(ctx context.Context, profileName string,
	ev *profile.Evaluation, def registry.ToolDef, rawArgs json.RawMessage) (out *mcp.CallToolResult, appErrOut *AppError) {

	start := time.Now()
	log := r.loggerFor(ctx)
	debug := log != nil && log.Enabled(ctx, slog.LevelDebug)
	if debug {
		log.Debug("tool call start",
			"profile", profileName,
			"upstream", def.Key.Upstream,
			"tool", def.ExposedName,
			"raw_tool", def.Key.Tool,
		)
	}
	resultBytes := int64(-1)
	defer func() {
		if !debug {
			return
		}
		attrs := []any{
			"profile", profileName,
			"upstream", def.Key.Upstream,
			"tool", def.ExposedName,
			"raw_tool", def.Key.Tool,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if appErrOut != nil {
			attrs = append(attrs, "result", "error", "reason", appErrOut.Reason)
		} else {
			attrs = append(attrs, "result", "ok")
			if out != nil {
				attrs = append(attrs, "is_error", out.IsError)
			}
			if resultBytes >= 0 {
				attrs = append(attrs, "result_bytes", resultBytes)
			}
		}
		log.Debug("tool call complete", attrs...)
	}()

	args, err := decodeArguments(rawArgs)
	if err != nil {
		return nil, appErr(0, "invalid params: tool arguments must be a JSON object", "schema_invalid")
	}
	loaded := auth.LoadedFromContext(ctx)
	if loaded != nil && loaded.Vals.ValidateArguments {
		if err := r.validateToolArgs(def, args, loaded.Vals); err != nil {
			return nil, appErr(0, "invalid params: tool arguments do not match inputSchema", "schema_invalid")
		}
	}

	lim := r.limiterFor(profileName)
	release, retryAfter, ok := lim.acquire(ctx)
	if !ok {
		if ctx.Err() != nil {
			return nil, &AppError{Code: -1, Reason: "cancelled"}
		}
		return nil, &AppError{Code: CodeRateLimited, Message: "rate or concurrency limit exceeded", Reason: "limit_concurrency", RetryAfter: retryAfter}
	}
	defer release()

	// Track result metrics.
	if r.metrics != nil {
		r.metrics.ToolCallsTotal.WithLabelValues(profileName, def.Key.Upstream, "attempt").Inc()
	}
	res, err := r.mgr.CallTool(ctx, def.Key.Upstream, profileName, def.Key.Tool, args)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled {
			return nil, &AppError{Code: -1, Reason: "cancelled_by_client"}
		}
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
			return nil, appErr(CodeRequestTimeout, "upstream request timed out", "upstream_timeout")
		}
		var urpc *upstream.UpstreamRPCError
		if errors.As(err, &urpc) {
			return nil, appErr(CodeUpstreamProtocol, "upstream protocol error", "upstream_protocol_error")
		}
		if errors.Is(err, upstream.ErrProcessLimit) {
			return nil, appErr(CodeProcessLimit, "process limit exceeded", "limit_process")
		}
		if errors.Is(err, upstream.ErrUnavailable) || errors.Is(err, upstream.ErrCircuitOpen) ||
			errors.Is(err, upstream.ErrStopped) || errors.Is(err, transport.ErrSSRFBlocked) {
			reason := "upstream_unavailable"
			if errors.Is(err, transport.ErrSSRFBlocked) {
				reason = "ssrf_blocked"
			} else if errors.Is(err, upstream.ErrCircuitOpen) {
				reason = "circuit_open"
			}
			return nil, appErr(CodeUpstreamDown, "upstream unavailable", reason)
		}
		return nil, appErr(CodeUpstreamDown, "upstream unavailable", "upstream_transport_error")
	}
	if res == nil {
		res = &mcp.CallToolResult{}
	}
	if res.NeedsInput() {
		return nil, appErr(CodeUnsupportedCap, "upstream requires client input which is not supported", "mrtr_unsupported")
	}
	filterResultMeta(res)
	if loaded != nil || debug {
		b, merr := json.Marshal(res)
		if merr == nil {
			resultBytes = int64(len(b))
			if loaded != nil && resultBytes > loaded.Vals.MaxCallResultBytes {
				return nil, appErr(CodeResultTooLarge, "tool result too large", "result_too_large")
			}
		}
	}
	if r.metrics != nil {
		r.metrics.ToolCallsTotal.WithLabelValues(profileName, def.Key.Upstream, "ok").Inc()
	}
	return res, nil
}

func filterResultMeta(res *mcp.CallToolResult) {
	if res == nil || res.Meta == nil {
		return
	}
	nm := mcp.Meta{}
	for k, v := range res.Meta {
		if k == mcp.MetaKeyServerInfo {
			continue
		}
		if strings.HasPrefix(k, "io.modelcontextprotocol/") ||
			k == "traceparent" || k == "tracestate" || k == "baggage" {
			nm[k] = v
		}
	}
	if len(nm) == 0 {
		res.Meta = nil
	} else {
		res.Meta = nm
	}
}

func decodeArguments(raw json.RawMessage) (map[string]any, error) {
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		return map[string]any{}, nil
	}
	if trim[0] != '{' {
		return nil, errors.New("arguments must be an object")
	}
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// ---- schema validation ----

func (r *Router) validateToolArgs(def registry.ToolDef, args map[string]any, vals config.Values) error {
	if def.Original == nil {
		return nil
	}
	schemaRaw, err := registry.SchemaBytes(def.Original.InputSchema)
	if err != nil || len(schemaRaw) == 0 {
		return nil
	}
	if len(schemaRaw) > vals.MaxSchemaBytes {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(schemaRaw, &m); err != nil {
		return nil
	}
	// Only default (2020-12) schemas are validated.
	if s, ok := m["$schema"].(string); ok && s != "" &&
		s != "https://json-schema.org/draft/2020-12/schema" {
		return nil
	}
	// root must be object
	if typ, ok := m["type"].(string); ok && typ != "object" {
		return nil
	}
	if !safeRefs(schemaRaw) {
		return nil
	}
	sum := sha256.Sum256(schemaRaw)
	key := string(sum[:])
	r.valMu.Lock()
	entry := r.validators[key]
	r.valMu.Unlock()
	if entry == nil {
		entry = &validatorEntry{}
		// bounded complexity
		if bytes.Count(schemaRaw, []byte("{")) > 10000 {
			entry.skip = true
		} else {
			var sc jsonschema.Schema
			if err := json.Unmarshal(schemaRaw, &sc); err != nil {
				entry.skip = true
			} else if resolved, err := sc.Resolve(nil); err != nil {
				entry.skip = true
			} else {
				entry.resolved = resolved
			}
		}
		r.valMu.Lock()
		if len(r.validators) > 4096 {
			r.validators = map[string]*validatorEntry{}
		}
		r.validators[key] = entry
		r.valMu.Unlock()
	}
	if entry.skip || entry.resolved == nil {
		return nil
	}
	plain, err := toPlainJSON(args)
	if err != nil {
		return err
	}
	return entry.resolved.Validate(plain)
}

func safeRefs(raw []byte) bool {
	var m any
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for _, key := range []string{"$ref", "$dynamicRef", "$recursiveRef"} {
				if ref, ok := x[key].(string); ok {
					if !strings.HasPrefix(ref, "#") {
						return false // external ref: do not validate
					}
				}
			}
			for _, vv := range x {
				if !walk(vv) {
					return false
				}
			}
		case []any:
			for _, vv := range x {
				if !walk(vv) {
					return false
				}
			}
		}
		return true
	}
	return walk(m)
}

func toPlainJSON(v any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			p, err := toPlainJSON(vv)
			if err != nil {
				return nil, err
			}
			out[k] = p
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			p, err := toPlainJSON(vv)
			if err != nil {
				return nil, err
			}
			out[i] = p
		}
		return out, nil
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return nil, err
		}
		return f, nil
	default:
		return v, nil
	}
}

// ---- find_tools ----

type findArgs struct {
	Query  string `json:"query"`
	Server string `json:"server"`
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}

func (r *Router) handleFind(ctx context.Context, profileName string, ev *profile.Evaluation, view *registry.View, loaded *config.Loaded, raw json.RawMessage) (*mcp.CallToolResult, error) {
	start := time.Now()
	log := r.loggerFor(ctx)
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		trim = []byte("{}")
	}
	if trim[0] != '{' {
		return nil, rpcInvalidParams("invalid params: find_tools arguments must be an object")
	}
	var fa findArgs
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fa); err != nil {
		return nil, rpcInvalidParams("invalid params: " + err.Error())
	}
	if fa.Limit < 0 || fa.Limit > loaded.Vals.SearchMaxLimit {
		return nil, rpcInvalidParams("invalid params: limit out of range")
	}
	params := discovery.Params{Query: fa.Query, Server: fa.Server, Limit: fa.Limit, Cursor: fa.Cursor}
	res, err := discovery.Find(ev, view, loaded.Vals, params)
	if err != nil {
		return nil, rpcInvalidParams(err.Error())
	}
	// Trim page if result too large.
	for {
		out, err := findToolResult(res)
		if err == nil && int64(len(out.text)) <= loaded.Vals.MaxCallResultBytes {
			if log != nil && log.Enabled(ctx, slog.LevelDebug) {
				effective := params.Limit
				if effective == 0 {
					effective = loaded.Vals.SearchDefaultLimit
				}
				log.Debug("find_tools complete",
					"profile", profileName,
					"server", fa.Server,
					"query_bytes", len(fa.Query),
					"limit", effective,
					"returned", len(res.Tools),
					"total", res.Total,
					"has_next_cursor", res.NextCursor != "",
					"suggestions", len(res.Suggestions),
					"result_bytes", len(out.text),
					"duration_ms", time.Since(start).Milliseconds(),
				)
			}
			return out.result, nil
		}
		if len(res.Tools) <= 1 {
			return nil, toRPCError(appErr(CodeResultTooLarge, "tool result too large", "result_too_large"))
		}
		newLimit := len(res.Tools) - 1
		if newLimit < 1 {
			newLimit = 1
		}
		params.Limit = newLimit
		res, err = discovery.Find(ev, view, loaded.Vals, params)
		if err != nil {
			return nil, rpcInvalidParams(err.Error())
		}
	}
}

type encodedFind struct {
	text   string
	result *mcp.CallToolResult
}

func findToolResult(res *discovery.Result) (*encodedFind, error) {
	b, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	out := &mcp.CallToolResult{
		Content:           []mcp.Content{&mcp.TextContent{Text: string(b)}},
		StructuredContent: json.RawMessage(b),
	}
	return &encodedFind{text: string(b), result: out}, nil
}

// ---- call_tool ----

type callToolArgs struct {
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func toolError(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

func (r *Router) handleCallTool(ctx context.Context, profileName string, ev *profile.Evaluation, view *registry.View, loaded *config.Loaded, raw json.RawMessage) (*mcp.CallToolResult, error) {
	trim := bytes.TrimSpace(raw)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		trim = []byte("{}")
	}
	if trim[0] != '{' {
		return nil, rpcInvalidParams("invalid params: call_tool arguments must be an object")
	}
	var ca callToolArgs
	dec := json.NewDecoder(bytes.NewReader(trim))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ca); err != nil {
		return nil, rpcInvalidParams("invalid params: " + err.Error())
	}
	ca.Server = strings.TrimSpace(ca.Server)
	ca.Tool = strings.TrimSpace(ca.Tool)
	ca.Name = strings.TrimSpace(ca.Name)
	hasName := ca.Name != ""
	hasServerTool := ca.Server != "" || ca.Tool != ""
	if hasName && hasServerTool {
		return nil, rpcInvalidParams("invalid params: use either name or server+tool, not both")
	}
	if !hasName && !(ca.Server != "" && ca.Tool != "") {
		return nil, rpcInvalidParams("invalid params: call_tool requires name, or server and tool")
	}
	if len(bytes.TrimSpace(ca.Arguments)) > 0 && !bytes.Equal(bytes.TrimSpace(ca.Arguments), []byte("null")) {
		if bytes.TrimSpace(ca.Arguments)[0] != '{' {
			return nil, rpcInvalidParams("invalid params: arguments must be an object")
		}
	}
	if log := r.loggerFor(ctx); log != nil && log.Enabled(ctx, slog.LevelDebug) {
		log.Debug("call_tool request",
			"profile", profileName,
			"server", ca.Server,
			"tool", ca.Tool,
			"name", ca.Name,
			"arguments_bytes", len(bytes.TrimSpace(ca.Arguments)),
		)
	}

	resolve := func() (registry.ToolDef, bool) {
		var def registry.ToolDef
		var found bool
		if hasName {
			def, found = ev.VisibleByExposed[ca.Name]
		} else {
			def, found = ev.FindVisible(ca.Server, ca.Tool)
			if !found {
				if d, ok := ev.VisibleByExposed[ca.Tool]; ok && d.Key.Upstream == ca.Server {
					def, found = d, true
				}
			}
		}
		return def, found
	}
	def, found := resolve()
	if !found {
		// Trigger lazy discovery if tools/list was not called yet.
		r.mgr.EnsureAllForProfile(ctx, profileName)
		view = r.mgr.View()
		ev = profile.Evaluate(loaded.Profiles[profileName], view, loaded)
		def, found = resolve()
	}
	if !found {
		r.logToolEvent(ctx, profileName, ca.Server, ca.Tool, "denied", "unknown_tool")
		return toolError("tool not found or not permitted"), nil
	}
	// call_tool can call any visible tool; no directness restriction.
	res, ae := r.invoke(ctx, profileName, ev, def, ca.Arguments)
	if ae != nil {
		r.logToolEvent(ctx, profileName, def.Key.Upstream, def.ExposedName, "error", ae.Reason)
		if ae.Code == -1 {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, context.Canceled
		}
		return toolError(callToolErrText(ae)), nil
	}
	return res, nil
}

func callToolErrText(ae *AppError) string {
	switch ae.Code {
	case 0:
		if ae.Reason == "schema_invalid" {
			return "invalid tool arguments"
		}
		return "invalid tool arguments"
	case CodeRequestTimeout:
		return "request timed out"
	case CodeUpstreamDown:
		return "upstream unavailable"
	case CodeRateLimited:
		return "rate or concurrency limit exceeded"
	case CodeProcessLimit:
		return "process limit exceeded"
	case CodeResultTooLarge:
		return "result too large"
	case CodeUnsupportedCap:
		return "upstream requires client input which is not supported"
	case CodeUpstreamProtocol:
		return "upstream protocol error"
	default:
		return "upstream unavailable"
	}
}
