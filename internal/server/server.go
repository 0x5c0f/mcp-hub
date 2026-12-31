// Package server implements the HTTP entrypoint, dual-era MCP dispatch,
// per-profile MCP servers, middleware, health endpoints and hot reload.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/profile"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/router"
	"github.com/0x5c0f/mcp-hub/internal/upstream"
)

type ctxKey int

const requestIDKey ctxKey = 1

// internalRequestIDHeader carries the per-HTTP-request id through the SDK's
// long-lived stateful session context (which otherwise retains only the
// initialize request's context). It is set by this server on every incoming
// request and is never forwarded to upstreams or logged.
const internalRequestIDHeader = "X-Mcp-Hub-Internal-Request-Id"

type profileServer struct {
	srv   *mcp.Server
	tools map[string]string // exposed name -> signature
}

// Server is the HTTP + MCP server.
type Server struct {
	cfg     atomic.Pointer[config.Loaded]
	router  *router.Router
	mgr     *upstream.Manager
	store   *registry.Store
	logger  *slog.Logger
	sdkLog  *slog.Logger
	metrics *observability.Metrics
	version string

	mu       sync.Mutex
	profiles map[string]*profileServer
	authFp   string

	stateless atomic.Pointer[mcp.StreamableHTTPHandler]
	stateful  atomic.Pointer[mcp.StreamableHTTPHandler]

	semMu  sync.Mutex
	sem    chan struct{}
	sseSem chan struct{}

	connMu sync.Mutex
	conns  map[net.Conn]struct{}

	httpSrv *http.Server
	ln      net.Listener

	metricsEnabled atomic.Bool
}

// New builds a Server (handlers ready, not listening).
func New(loaded *config.Loaded, mgr *upstream.Manager, rt *router.Router, logger *slog.Logger, metrics *observability.Metrics, version string) *Server {
	s := &Server{
		mgr:      mgr,
		router:   rt,
		store:    mgr.Store(),
		logger:   logger,
		sdkLog:   observability.NewSDKLogger(loaded.Vals.LogLevel, loaded.Vals.LogFormat, loaded.Vals.MaxLogFieldBytes),
		metrics:  metrics,
		version:  version,
		profiles: map[string]*profileServer{},
		conns:    map[net.Conn]struct{}{},
		sseSem:   make(chan struct{}, 256),
	}
	s.cfg.Store(loaded)
	s.authFp = authFingerprint(loaded)
	s.metricsEnabled.Store(loaded.Vals.MetricsEnabled)
	s.sem = make(chan struct{}, loaded.Vals.MaxConcurrentRequests)
	s.router.UpdateConfig(loaded)
	s.initMetricsForConfig(loaded)
	mgr.OnChange = func() { s.syncProfiles() }
	mgr.Reconcile(loaded)
	s.initMCPHandlers()
	s.syncProfiles()
	s.httpSrv = &http.Server{
		Addr:              loaded.Vals.Listen,
		Handler:           s.rootHandler(),
		ReadHeaderTimeout: loaded.Vals.ReadHeaderTimeout,
		ReadTimeout:       loaded.Vals.ReadTimeout,
		WriteTimeout:      loaded.Vals.WriteTimeout,
		IdleTimeout:       loaded.Vals.IdleTimeout,
		MaxHeaderBytes:    loaded.Vals.MaxHeaderBytes,
		ConnState:         s.connState,
	}
	return s
}

func (s *Server) connState(c net.Conn, st http.ConnState) {
	s.connMu.Lock()
	switch st {
	case http.StateNew, http.StateActive, http.StateIdle:
		s.conns[c] = struct{}{}
	case http.StateClosed, http.StateHijacked:
		delete(s.conns, c)
	}
	s.connMu.Unlock()
}

func (s *Server) captureConns() []net.Conn {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	out := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		out = append(out, c)
	}
	return out
}

// Start listens and serves in background.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.cfg.Load().Vals.Listen)
	if err != nil {
		return err
	}
	s.ln = ln
	s.httpSrv.Addr = ln.Addr().String()
	go func() {
		err := s.httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) && s.logger != nil {
			s.logger.Error("http server stopped", "error", err.Error())
		}
	}()
	return nil
}

// Handler returns the root HTTP handler (useful for tests).
func (s *Server) Handler() http.Handler { return s.rootHandler() }

func (s *Server) initMetricsForConfig(loaded *config.Loaded) {
	if s.metrics == nil || loaded == nil {
		return
	}
	for name := range loaded.Profiles {
		s.metrics.ActiveRequests.WithLabelValues(name).Set(0)
	}
	for _, eff := range loaded.Upstreams() {
		if eff.Enabled {
			s.metrics.UpstreamErrors.WithLabelValues(eff.Config.Name, eff.Config.Transport, "none").Add(0)
		}
	}
}

// CurrentVals returns the current snapshot values.
func (s *Server) CurrentVals() config.Values { return s.cfg.Load().Vals }

// Addr returns the listening address.
func (s *Server) Addr() string {
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.cfg.Load().Vals.Listen
}

// Shutdown gracefully stops HTTP and upstreams.
func (s *Server) Shutdown(ctx context.Context, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	if s.httpSrv != nil {
		hctx, cancel := context.WithDeadline(ctx, deadline)
		_ = s.httpSrv.Shutdown(hctx)
		cancel()
	}
	// Close any lingering connections (SSE streams).
	for _, c := range s.captureConns() {
		_ = c.Close()
	}
	remaining := time.Until(deadline)
	if remaining < 100*time.Millisecond {
		remaining = 100 * time.Millisecond
	}
	s.mgr.StopAll(remaining)
}

// Prewarm starts initialisation of critical upstreams.
func (s *Server) Prewarm(ctx context.Context) { s.mgr.PrewarmCritical(ctx) }

// Reload applies a validated new configuration.
func (s *Server) Reload(loaded *config.Loaded) {
	old := s.cfg.Load()
	authChanged := authNeedsInvalidation(old, loaded)

	s.cfg.Store(loaded)
	s.authFp = authFingerprint(loaded)
	s.metricsEnabled.Store(loaded.Vals.MetricsEnabled)
	// update global concurrency semaphore
	s.semMu.Lock()
	s.sem = make(chan struct{}, loaded.Vals.MaxConcurrentRequests)
	s.semMu.Unlock()

	s.router.UpdateConfig(loaded)
	s.initMetricsForConfig(loaded)
	s.mgr.Reconcile(loaded)
	s.syncProfiles()
	if authChanged {
		// Recreate SDK handlers so old legacy sessions (bound to the previous
		// profile/snapshot and TokenInfo.UserID) are no longer reachable.
		s.initMCPHandlers()
	}

	if authChanged {
		snapConns := s.captureConns()
		closeAll := func() {
			for _, c := range snapConns {
				_ = c.Close()
			}
		}
		if loaded.Vals.CancelInflightOnAuthChange {
			closeAll()
		} else {
			d := loaded.Vals.AuthDrainTimeout
			time.AfterFunc(d, closeAll)
		}
	}
}

// authNeedsInvalidation reports whether existing legacy sessions might carry
// stale authorization: auth toggled, any existing token changed/removed, or
// any existing profile changed/removed. Adding a new token/profile alone does
// not invalidate existing sessions.
func authNeedsInvalidation(old, new *config.Loaded) bool {
	if old == nil || new == nil {
		return true
	}
	if old.Vals.AuthEnabled != new.Vals.AuthEnabled {
		return true
	}
	newTok := make(map[string]config.TokenEntry, len(new.Tokens))
	for _, t := range new.Tokens {
		newTok[t.Name] = t
	}
	for _, t := range old.Tokens {
		nt, ok := newTok[t.Name]
		if !ok || nt != t {
			return true
		}
	}
	for name, p := range old.Profiles {
		np, ok := new.Profiles[name]
		if !ok || !reflect.DeepEqual(p, np) {
			return true
		}
	}
	return false
}

func authFingerprint(l *config.Loaded) string {
	if l == nil {
		return ""
	}
	type fp struct {
		Enabled  bool
		Tokens   []config.TokenEntry
		Profiles map[string]*config.ResolvedProfile
	}
	toks := append([]config.TokenEntry(nil), l.Tokens...)
	sort.Slice(toks, func(i, j int) bool { return toks[i].Name < toks[j].Name })
	b, _ := json.Marshal(fp{Enabled: l.Vals.AuthEnabled, Tokens: toks, Profiles: l.Profiles})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Server) rootHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := newRequestID()
		tw := &trackingWriter{ResponseWriter: w}
		w = tw
		w.Header().Set("X-Request-Id", reqID)
		r.Header.Set(internalRequestIDHeader, reqID)
		ctx := context.WithValue(r.Context(), requestIDKey, reqID)
		loaded := s.cfg.Load()
		ctx = auth.WithLoaded(ctx, loaded)
		// panic recover + debug HTTP access log
		defer func() {
			if rec := recover(); rec != nil {
				if s.logger != nil {
					s.logger.Error("panic in http handler", "request_id", reqID, "error", fmt.Sprint(rec))
				}
				if !tw.wrote.Load() {
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
				}
			}
			if s.logger != nil {
				status := int(tw.status.Load())
				if status == 0 {
					status = http.StatusOK
				}
				// Skip successful GET probes for health/metrics to keep DEBUG
				// focused on MCP traffic; errors are still logged.
				quiet := r.Method == http.MethodGet && status == http.StatusOK &&
					(r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || r.URL.Path == "/metrics")
				if !quiet {
					s.logger.Debug("http request",
						"request_id", reqID,
						"http_method", r.Method,
						"http_path", r.URL.Path,
						"http_status", status,
						"response_bytes", tw.bytes.Load(),
						"duration_ms", time.Since(start).Milliseconds(),
					)
				}
			}
		}()
		r = r.WithContext(ctx)

		if !s.checkHost(r, loaded) || !s.checkOrigin(r, loaded) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}

		mcpPath := loaded.Vals.MCPPath
		switch {
		case r.URL.Path == "/healthz":
			s.handleHealthz(w, r)
		case r.URL.Path == "/readyz":
			s.handleReadyz(w, r)
		case r.URL.Path == "/metrics":
			s.handleMetrics(w, r, loaded)
		case r.URL.Path == mcpPath:
			s.handleMCP(w, r, loaded, start, reqID)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

type trackingWriter struct {
	http.ResponseWriter
	wrote  atomic.Bool
	status atomic.Int32
	bytes  atomic.Int64
}

func (t *trackingWriter) WriteHeader(code int) {
	if t.wrote.CompareAndSwap(false, true) {
		t.status.Store(int32(code))
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *trackingWriter) Write(b []byte) (int, error) {
	if t.wrote.CompareAndSwap(false, true) {
		t.status.Store(http.StatusOK)
	}
	n, err := t.ResponseWriter.Write(b)
	t.bytes.Add(int64(n))
	return n, err
}

func (t *trackingWriter) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (t *trackingWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request, loaded *config.Loaded, _ time.Time, _ string) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// Authentication + profile binding, then global concurrency limit, then dispatch.
	authed := auth.RequireWithProfile()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prof := auth.ProfileFromContext(r.Context())
		if s.metrics != nil {
			g := s.metrics.ActiveRequests.WithLabelValues(prof)
			g.Inc()
			defer g.Dec()
		}
		s.dualHandler().ServeHTTP(w, r)
	}))
	authed.ServeHTTP(w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	unready := s.mgr.CriticalUnready()
	if unready == nil {
		unready = []string{}
	}
	if len(unready) > 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "critical_unready": unready})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "critical_unready": unready})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request, loaded *config.Loaded) {
	if !loaded.Vals.MetricsEnabled || s.metrics == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if loaded.Vals.AuthEnabled && loaded.Vals.MetricsRequireAuth {
		auth.RequireWithProfile()(s.metrics.Handler()).ServeHTTP(w, r)
		return
	}
	if !isLoopbackRemote(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	s.metrics.Handler().ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func isLoopbackRemote(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return host == "localhost"
	}
	return addr.IsLoopback()
}

func normalizeHostPort(h string) string {
	h = strings.TrimSpace(strings.ToLower(h))
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	} else {
		h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	}
	return h
}

func (s *Server) checkHost(r *http.Request, loaded *config.Loaded) bool {
	reqHost := normalizeHostPort(r.Host)
	for _, h := range loaded.Vals.AllowedHosts {
		if normalizeHostPort(h) == reqHost {
			return true
		}
	}
	return false
}

func (s *Server) checkOrigin(r *http.Request, loaded *config.Loaded) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	ou, err := url.Parse(origin)
	if err != nil || ou.Scheme == "" || ou.Host == "" || ou.User != nil {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if originKey(ou.Scheme, ou.Host) == originKey(scheme, r.Host) {
		return true
	}
	for _, allowed := range loaded.Vals.AllowedOrigins {
		au, err := url.Parse(allowed)
		if err != nil {
			continue
		}
		if originKey(au.Scheme, au.Host) == originKey(ou.Scheme, ou.Host) {
			return true
		}
	}
	return false
}

func originKey(scheme, host string) string {
	scheme = strings.ToLower(scheme)
	host = strings.ToLower(host)
	if h, p, err := net.SplitHostPort(host); err == nil {
		if (scheme == "http" && p == "80") || (scheme == "https" && p == "443") {
			host = h
		} else {
			host = net.JoinHostPort(h, p)
		}
	}
	return scheme + "://" + host
}

// syncProfiles reconciles per-profile *mcp.Server tool registrations.
func (s *Server) syncProfiles() {
	loaded := s.cfg.Load()
	if loaded == nil {
		return
	}
	view := s.mgr.View()
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, prof := range loaded.Profiles {
		ps := s.profiles[name]
		if ps == nil {
			opts := &mcp.ServerOptions{
				Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
				Logger:       s.sdkLog,
				Instructions: "mcp-hub aggregated MCP server. Upstream tools are named <server>__<tool>. When tools are collapsed use find_tools to search and call_tool to invoke them.",
				SetCacheable: s.setCacheable,
			}
			srv := mcp.NewServer(&mcp.Implementation{Name: "mcp-hub", Version: s.version}, opts)
			srv.AddReceivingMiddleware(s.observeMiddleware)
			ps = &profileServer{srv: srv, tools: map[string]string{}}
			s.profiles[name] = ps
		}
		ev := profile.Evaluate(prof, view, loaded)
		desired := map[string]*mcp.Tool{}
		for _, d := range ev.Direct {
			desired[d.ExposedName] = exposedTool(d)
		}
		if ev.Collapsed {
			desired["find_tools"] = findToolsTool(loaded.Vals.SearchDefaultLimit, loaded.Vals.SearchMaxLimit)
			desired["call_tool"] = callToolsTool()
		}
		var remove []string
		for n := range ps.tools {
			if _, ok := desired[n]; !ok {
				remove = append(remove, n)
			}
		}
		if len(remove) > 0 {
			func() {
				defer func() {
					if rec := recover(); rec != nil && s.logger != nil {
						s.logger.Error("panic removing tools", "profile", name, "error", fmt.Sprint(rec))
					}
				}()
				ps.srv.RemoveTools(remove...)
			}()
			for _, n := range remove {
				delete(ps.tools, n)
			}
		}
		for n, t := range desired {
			sig := toolSig(t)
			if old, ok := ps.tools[n]; ok && old == sig {
				continue
			}
			okAdd := func() (ok bool) {
				defer func() {
					if rec := recover(); rec != nil {
						ok = false
						if s.logger != nil {
							s.logger.Warn("dropping tool rejected by SDK", "profile", name, "tool", n, "error", fmt.Sprint(rec))
						}
					}
				}()
				ps.srv.AddTool(t, s.toolHandler)
				return true
			}()
			if okAdd {
				ps.tools[n] = sig
			}
		}
	}
	for name := range s.profiles {
		if _, ok := loaded.Profiles[name]; !ok {
			delete(s.profiles, name)
		}
	}
}

func toolSig(t *mcp.Tool) string {
	b, _ := json.Marshal(t)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Server) toolHandler(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if req == nil || req.Params == nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid params"}
	}
	ctx = s.currentRequestContext(ctx)
	return s.router.Call(ctx, req.Params.Name, req.Params.Arguments)
}

// currentRequestContext rebinds the request snapshot and profile from the
// current configuration, using the authenticated token identity. This is
// defence in depth for legacy stateful sessions whose SDK connection context
// was captured at initialize time.
func (s *Server) currentRequestContext(ctx context.Context) context.Context {
	loaded := s.cfg.Load()
	if loaded == nil {
		return ctx
	}
	ctx = auth.WithLoaded(ctx, loaded)
	if !loaded.Vals.AuthEnabled {
		return auth.WithProfile(ctx, "default")
	}
	tokenName := auth.TokenNameFromContext(ctx)
	if tokenName == "" {
		return auth.WithProfile(ctx, "")
	}
	for _, te := range loaded.Tokens {
		if te.Name == tokenName && !te.Disabled {
			if _, ok := loaded.Profiles[te.Profile]; ok {
				return auth.WithProfile(ctx, te.Profile)
			}
			break
		}
	}
	return auth.WithProfile(ctx, "")
}

func unsupportedMethod(method string) bool {
	if strings.HasPrefix(method, "resources/") || strings.HasPrefix(method, "prompts/") {
		return true
	}
	switch method {
	case "completion/complete", "logging/setLevel":
		return true
	}
	return false
}

func (s *Server) observeMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if unsupportedMethod(method) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
		}
		start := time.Now()
		ctx = s.currentRequestContext(ctx)
		rid, _ := ctx.Value(requestIDKey).(string)
		if req != nil {
			if extra := req.GetExtra(); extra != nil && extra.Header != nil {
				if cur := extra.Header.Get(internalRequestIDHeader); cur != "" {
					rid = cur
				}
			}
		}
		log := s.logger
		if log != nil {
			// Attach a request-scoped logger so router/manager debug logs can
			// be correlated with this MCP request via request_id.
			log = log.With("request_id", rid)
			ctx = observability.ContextWithLogger(ctx, log)
		}
		profile := auth.ProfileFromContext(ctx)
		if method == "tools/list" || method == "tools/call" {
			s.mgr.EnsureAllForProfile(ctx, profile)
		}
		res, err := next(ctx, method, req)
		result := "ok"
		errCode := ""
		reason := ""
		if err != nil {
			result = "error"
			errCode = errorCodeString(err)
			reason = errorReason(err)
		}
		if s.metrics != nil {
			s.metrics.ObserveRequest(profile, method, result, time.Since(start))
		}
		if log != nil {
			tool, debugFields := describeMCPRequest(req, res)
			attrs := []any{
				"profile", profile,
				"method", method,
				"duration_ms", time.Since(start).Milliseconds(),
				"result", result,
				"error_code", errCode,
			}
			if tool != "" {
				attrs = append(attrs, "tool", tool)
			}
			if reason != "" {
				attrs = append(attrs, "error_reason", reason)
			}
			if log.Enabled(ctx, slog.LevelDebug) {
				attrs = append(attrs, debugFields...)
			}
			log.Info("mcp request", attrs...)
		}
		return res, err
	}
}

// describeMCPRequest returns the exposed tool name for tools/call and
// level-appropriate safe metadata. It never inspects or logs arguments or
// result payloads.
func describeMCPRequest(req mcp.Request, res mcp.Result) (string, []any) {
	var tool string
	var fields []any
	if req != nil {
		switch p := req.GetParams().(type) {
		case *mcp.CallToolParams:
			if p != nil {
				tool = p.Name
			}
		case *mcp.CallToolParamsRaw:
			if p != nil {
				tool = p.Name
			}
		case *mcp.InitializeParams:
			if p != nil {
				if p.ProtocolVersion != "" {
					fields = append(fields, "protocol_version", p.ProtocolVersion)
				}
				if p.ClientInfo != nil {
					fields = append(fields, "client", p.ClientInfo.Name)
					if p.ClientInfo.Version != "" {
						fields = append(fields, "client_version", p.ClientInfo.Version)
					}
				}
			}
		}
	}
	if res != nil {
		switch r := res.(type) {
		case *mcp.ListToolsResult:
			if r != nil {
				fields = append(fields, "tools_count", len(r.Tools), "has_next_cursor", r.NextCursor != "")
			}
		case *mcp.CallToolResult:
			if r != nil {
				fields = append(fields, "is_error", r.IsError)
			}
		}
	}
	return tool, fields
}

// errorReason extracts the controlled reason from an application JSON-RPC
// error's data object (never the free-form message).
func errorReason(err error) string {
	var je *jsonrpc.Error
	if !errors.As(err, &je) || len(je.Data) == 0 {
		return ""
	}
	var d struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(je.Data, &d) != nil {
		return ""
	}
	return d.Reason
}

func errorCodeString(err error) string {
	return classifyError(err)
}

func (s *Server) setCacheable(ctx context.Context, req mcp.Request, c *mcp.Cacheable) {
	loaded := s.cfg.Load()
	if loaded == nil {
		return
	}
	switch req.GetParams().(type) {
	case *mcp.ListToolsParams:
		c.TTLMs = int(loaded.Vals.ListTTL / time.Millisecond)
		c.CacheScope = "private"
	case *mcp.DiscoverParams:
		c.TTLMs = 60000
		c.CacheScope = "public"
	default:
		c.TTLMs = 0
		c.CacheScope = "private"
	}
}

var _ = upstream.StateReady
