// Package observability provides structured logging helpers and Prometheus metrics.
package observability

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type writerBox struct{ w io.Writer }

var (
	logLevelVar = new(slog.LevelVar)
	logWriter   atomic.Value // writerBox
)

func init() {
	logLevelVar.Set(slog.LevelInfo)
	logWriter.Store(writerBox{os.Stderr})
}

func parseLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// SetLevel updates the process-wide log level (used at startup and hot reload).
func SetLevel(level string) { logLevelVar.Set(parseLevel(level)) }

// SetOutput sets the process-wide log writer (e.g. --log-file).
func SetOutput(w io.Writer) {
	if w != nil {
		logWriter.Store(writerBox{w})
	}
}

func currentLogWriter() io.Writer {
	if b, ok := logWriter.Load().(writerBox); ok && b.w != nil {
		return b.w
	}
	return os.Stderr
}

// NewLogger builds a slog logger with bounded field lengths.
func NewLogger(level, format string, maxFieldBytes int) *slog.Logger {
	SetLevel(level)
	return NewLoggerTo(nil, level, format, maxFieldBytes)
}

// NewLoggerTo is NewLogger writing to w (e.g. a log file for Windows services).
func NewLoggerTo(w io.Writer, level, format string, maxFieldBytes int) *slog.Logger {
	if w == nil {
		w = currentLogWriter()
	}
	SetLevel(level)
	if maxFieldBytes <= 0 {
		maxFieldBytes = 512
	}
	replace := func(groups []string, a slog.Attr) slog.Attr {
		if a.Value.Kind() == slog.KindString {
			s := a.Value.String()
			if len(s) > maxFieldBytes {
				s = truncateUTF8(s, maxFieldBytes)
			}
			return slog.String(a.Key, s)
		}
		return a
	}
	opts := &slog.HandlerOptions{Level: logLevelVar, ReplaceAttr: replace}
	var h slog.Handler
	if strings.EqualFold(format, "text") {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(h)
}

// sdkLeveler keeps SDK internals at warn or above while honoring error level.
type sdkLeveler struct{}

func (sdkLeveler) Level() slog.Level {
	l := logLevelVar.Level()
	if l < slog.LevelWarn {
		return slog.LevelWarn
	}
	return l
}

type sdkFilterHandler struct{ slog.Handler }

func (h sdkFilterHandler) Handle(ctx context.Context, r slog.Record) error {
	if isBenignSDKRecord(r) {
		return nil
	}
	return h.Handler.Handle(ctx, r)
}

func (h sdkFilterHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return sdkFilterHandler{h.Handler.WithAttrs(as)}
}

func (h sdkFilterHandler) WithGroup(name string) slog.Handler {
	return sdkFilterHandler{h.Handler.WithGroup(name)}
}

// isBenignSDKRecord drops a known-harmless SDK warning: tools/list_changed
// notifications emitted for short-lived stateless request streams that have
// already closed (no subscriber is connected). Real delivery failures still
// surface normally.
func isBenignSDKRecord(r slog.Record) bool {
	if r.Level != slog.LevelWarn || strings.Contains(r.Message, "\n") {
		return false
	}
	return strings.HasPrefix(r.Message, "calling notifications/") &&
		strings.HasSuffix(r.Message, "undelivered message: stream not connected or already closed")
}

// NewSDKLogger builds a logger for the go-sdk internals that drops
// session identifiers from log records and filters benign undelivered
// list_changed warnings for already-closed short-lived streams.
func NewSDKLogger(level, format string, maxFieldBytes int) *slog.Logger {
	// SDK lifecycle logs are noisy and carry session ids; only surface
	// warnings and errors (and always with session fields stripped).
	SetLevel(level)
	if maxFieldBytes <= 0 {
		maxFieldBytes = 512
	}
	replace := func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == "session_id" || a.Key == "session" {
			return slog.Attr{}
		}
		if a.Value.Kind() == slog.KindString {
			v := a.Value.String()
			if len(v) > maxFieldBytes {
				v = truncateUTF8(v, maxFieldBytes)
			}
			return slog.String(a.Key, v)
		}
		if a.Value.Kind() == slog.KindAny {
			if g, ok := a.Value.Any().(slog.LogValuer); ok {
				return slog.Any(a.Key, g)
			}
		}
		return a
	}
	opts := &slog.HandlerOptions{Level: sdkLeveler{}, ReplaceAttr: replace}
	var h slog.Handler
	w := currentLogWriter()
	if strings.EqualFold(format, "text") {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(sdkFilterHandler{h})
}

var urlRe = regexp.MustCompile(`https?://[^\s"'<>]+`)

// SanitizeError strips userinfo/query from URLs embedded in error text and
// collapses newlines so error messages remain safe for logs.
func SanitizeError(s string) string {
	s = urlRe.ReplaceAllStringFunc(s, func(u string) string {
		uu, err := url.Parse(u)
		if err != nil {
			return "<invalid-url>"
		}
		uu.User = nil
		if uu.RawQuery != "" {
			uu.RawQuery = ""
		}
		uu.Fragment = ""
		return uu.String()
	})
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", "; ")
	return s
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// SafeURL removes userinfo and query from a URL for logging.
func SafeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

// Metrics holds all Prometheus collectors for mcp-hub.
type Metrics struct {
	registry *prometheus.Registry

	RequestsTotal      *prometheus.CounterVec
	RequestDuration    *prometheus.HistogramVec
	UpstreamStatus     *prometheus.GaugeVec
	UpstreamErrors     *prometheus.CounterVec
	ActiveProcesses    prometheus.Gauge
	ActiveRequests     *prometheus.GaugeVec
	ToolsTotal         *prometheus.GaugeVec
	CircuitBreaker     *prometheus.GaugeVec
	ConfigReloadTotal  *prometheus.CounterVec
	ProcessStartsTotal *prometheus.CounterVec
	ToolCallsTotal     *prometheus.CounterVec
}

// NewMetrics creates a fresh registry with all collectors registered.
func NewMetrics() *Metrics {
	r := prometheus.NewRegistry()
	m := &Metrics{
		registry: r,
		RequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_hub_requests_total",
			Help: "Total MCP requests by profile, method and result.",
		}, []string{"profile", "method", "result"}),
		RequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "mcp_hub_request_duration_seconds",
			Help:    "MCP request duration in seconds.",
			Buckets: prometheus.DefBuckets,
		}, []string{"profile", "method"}),
		UpstreamStatus: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mcp_hub_upstream_status",
			Help: "Upstream status (1 for the current state).",
		}, []string{"upstream", "transport", "state"}),
		UpstreamErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_hub_upstream_errors_total",
			Help: "Upstream errors by reason.",
		}, []string{"upstream", "transport", "reason"}),
		ActiveProcesses: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "mcp_hub_active_processes",
			Help: "Number of active stdio upstream processes.",
		}),
		ActiveRequests: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mcp_hub_active_requests",
			Help: "Active MCP requests by profile.",
		}, []string{"profile"}),
		ToolsTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mcp_hub_tools_total",
			Help: "Number of tools known per upstream and state.",
		}, []string{"upstream", "state"}),
		CircuitBreaker: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "mcp_hub_circuit_breaker_state",
			Help: "Circuit breaker state (1 for current state).",
		}, []string{"upstream", "state"}),
		ConfigReloadTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_hub_config_reload_total",
			Help: "Config reload attempts by result.",
		}, []string{"result"}),
		ProcessStartsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_hub_process_starts_total",
			Help: "stdio upstream process starts by result.",
		}, []string{"upstream", "result"}),
		ToolCallsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "mcp_hub_tool_calls_total",
			Help: "Tool calls by profile, upstream and result.",
		}, []string{"profile", "upstream", "result"}),
	}
	r.MustRegister(
		m.RequestsTotal, m.RequestDuration, m.UpstreamStatus, m.UpstreamErrors,
		m.ActiveProcesses, m.ActiveRequests, m.ToolsTotal, m.CircuitBreaker,
		m.ConfigReloadTotal, m.ProcessStartsTotal, m.ToolCallsTotal,
	)
	return m
}

// Handler returns the Prometheus HTTP handler for this registry.
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *Metrics) SetUpstreamState(upstream, transport, state string) {
	if m == nil {
		return
	}
	for _, st := range []string{"Uninitialized", "Initializing", "Ready", "Degraded", "Failed", "Stopping", "Stopped"} {
		val := 0.0
		if st == state {
			val = 1
		}
		m.UpstreamStatus.WithLabelValues(upstream, transport, st).Set(val)
	}
}

func (m *Metrics) SetCircuit(upstream, state string) {
	if m == nil {
		return
	}
	for _, st := range []string{"closed", "open", "half_open"} {
		val := 0.0
		if st == state {
			val = 1
		}
		m.CircuitBreaker.WithLabelValues(upstream, st).Set(val)
	}
}

func (m *Metrics) SetTools(upstream string, ready, stale int) {
	if m == nil {
		return
	}
	m.ToolsTotal.WithLabelValues(upstream, "ready").Set(float64(ready))
	m.ToolsTotal.WithLabelValues(upstream, "stale").Set(float64(stale))
}

// RequestCounterKey returns labels for metrics.
func RequestLabels(profile, method, result string) (string, string, string) {
	if method == "" {
		method = "other"
	}
	switch method {
	case "initialize", "tools/list", "tools/call", "resources/list", "resources/read",
		"prompts/list", "prompts/get", "server/discover", "subscriptions/listen", "ping", "logging/setLevel":
	default:
		method = "other"
	}
	if profile == "" {
		profile = "anonymous"
	}
	return profile, method, result
}

// StartRequestTimer observes a request duration.
func (m *Metrics) ObserveRequest(profile, method, result string, d time.Duration) {
	if m == nil {
		return
	}
	p, meth, res := RequestLabels(profile, method, result)
	m.RequestsTotal.WithLabelValues(p, meth, res).Inc()
	m.RequestDuration.WithLabelValues(p, meth).Observe(d.Seconds())
}

// SlogWriter routes standard-library log output (if any) through a discard sink.
var _ = io.Discard

type loggerKey struct{}

// ContextWithLogger stores a request-scoped logger in ctx.
func ContextWithLogger(ctx context.Context, l *slog.Logger) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerKey{}, l)
}

// LoggerFromContext returns the logger stored in ctx, or fallback.
func LoggerFromContext(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if l, ok := ctx.Value(loggerKey{}).(*slog.Logger); ok && l != nil {
		return l
	}
	return fallback
}

// WithRequestID returns a logger bound with request_id.
func WithRequestID(l *slog.Logger, id string) *slog.Logger {
	if l == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return l.With("request_id", id)
}

var _ = context.Background
