package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

var (
	nameRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$`)
	longNameRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	envNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	tokenHashRe  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	refRe        = regexp.MustCompile(`\$\{(ENV|FILE):([^}]+)\}`)
	headerNameRe = regexp.MustCompile(`^[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+$`)
)

const maxConfigBytes = 4 << 20
const maxRefFileBytes = 64 << 10

var defaultEnvWhitelist = []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "TERM", "USER", "LOGNAME"}

var defaultEnvWhitelistWindows = []string{
	"PATH", "HOME", "USERPROFILE", "SystemRoot", "SystemDrive", "ComSpec", "PATHEXT",
	"APPDATA", "LOCALAPPDATA", "ProgramFiles", "ProgramW6432", "ProgramData",
	"TEMP", "TMP", "LANG", "TZ", "USERNAME", "NUMBER_OF_PROCESSORS", "OS",
	"PROCESSOR_ARCHITECTURE",
}
var defaultBehavioralEnv = []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "TERM", "USER", "LOGNAME"}

// LoadFile reads and validates a configuration file.
func LoadFile(path string) (*Loaded, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("config file: %w", err)
	}
	if st.Size() > maxConfigBytes {
		return nil, fmt.Errorf("config file too large: %d bytes (max %d)", st.Size(), maxConfigBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config file: %w", err)
	}
	return Parse(data)
}

// Overrides holds command-line/env overrides applied before validation.
type Overrides struct {
	Listen string
}

// LoadFile reads and validates a configuration file.
func LoadFileWithOverrides(path string, ov Overrides) (*Loaded, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("config file: %w", err)
	}
	if st.Size() > maxConfigBytes {
		return nil, fmt.Errorf("config file too large: %d bytes (max %d)", st.Size(), maxConfigBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config file: %w", err)
	}
	return ParseWithOverrides(data, ov)
}

// Parse parses YAML data with strict field checking and validates it.
func Parse(data []byte) (*Loaded, error) { return ParseWithOverrides(data, Overrides{}) }

func ParseWithOverrides(data []byte, ov Overrides) (*Loaded, error) {
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("config data too large: %d bytes (max %d)", len(data), maxConfigBytes)
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config error: parse: %w", err)
	}
	// Reject trailing documents / data.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("config error: parse: multiple YAML documents are not supported")
		}
		return nil, fmt.Errorf("config error: parse: %w", err)
	}
	if ov.Listen != "" {
		c.Server.Listen = ov.Listen
	}
	l, err := buildLoaded(&c)
	if err != nil {
		return nil, err
	}
	return l, nil
}

type problems []string

func (p *problems) addf(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

func (p problems) err() error {
	if len(p) == 0 {
		return nil
	}
	var b strings.Builder
	for i, s := range p {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("config error: ")
		b.WriteString(s)
	}
	return errors.New(b.String())
}

func buildLoaded(c *Config) (*Loaded, error) {
	var ps problems
	l := &Loaded{
		Config:          c,
		Profiles:        map[string]*ResolvedProfile{},
		resolvedEnvs:    map[*UpstreamConfig]map[string]string{},
		resolvedHeaders: map[*UpstreamConfig]map[string]string{},
	}

	// ---- version ----
	if c.Version == 0 {
		ps.addf("version: missing (required, supported: 1)")
	} else if c.Version != 1 {
		ps.addf("version: unsupported version %d (supported: 1)", c.Version)
	}

	// ---- resolve Values (defaults) ----
	v := &l.Vals
	v.Listen = c.Server.Listen
	if v.Listen == "" {
		v.Listen = "127.0.0.1:8080"
	}
	v.MCPPath = c.Server.MCPPath
	if v.MCPPath == "" {
		v.MCPPath = "/mcp"
	}
	v.AllowRemote = c.Server.AllowRemote
	v.AllowedHosts = c.Server.AllowedHosts
	v.AllowedOrigins = c.Server.AllowedOrigins
	v.MaxRequestBodyBytes = int64p(c.Server.MaxRequestBodyBytes, 1048576)
	v.MaxHeaderBytes = intp(c.Server.MaxHeaderBytes, 65536)
	v.MaxConcurrentRequests = intp(c.Server.MaxConcurrentRequests, 256)
	v.ReadHeaderTimeout = dur(c.Server.ReadHeaderTimeout, 10*time.Second)
	v.ReadTimeout = dur(c.Server.ReadTimeout, 30*time.Second)
	v.WriteTimeout = dur(c.Server.WriteTimeout, 0)
	v.IdleTimeout = dur(c.Server.IdleTimeout, 120*time.Second)
	v.ShutdownTimeout = dur(c.Server.ShutdownTimeout, 30*time.Second)
	v.SessionTimeout = dur(c.Server.SessionTimeout, 30*time.Minute)
	v.AuthEnabled = boolp(c.Auth.Enabled, true)

	v.CollapseThreshold = intp(c.Tools.CollapseThreshold, 10)
	v.SearchDefaultLimit = intp(c.Tools.SearchDefaultLimit, 5)
	v.SearchMaxLimit = intp(c.Tools.SearchMaxLimit, 50)
	v.AlwaysLoadVendorMeta = c.Tools.AlwaysLoadVendorMeta
	v.ValidateArguments = boolp(c.Tools.ValidateArguments, true)
	v.ListTTL = dur(c.Tools.ListTTL, 5*time.Minute)
	v.ListTimeout = dur(c.Tools.ListTimeout, 30*time.Second)
	v.MaxToolsPerUpstream = intp(c.Tools.MaxToolsPerUpstream, 1000)
	v.MaxSchemaBytes = intp(c.Tools.MaxSchemaBytes, 262144)
	v.MaxCallResultBytes = int64p(c.Tools.MaxCallResultBytes, 4194304)
	v.MaxFindQueryBytes = intp(c.Tools.MaxFindQueryBytes, 2048)
	v.MaxFindKeys = intp(c.Tools.MaxFindKeys, 64)
	v.MaxDescriptionBytes = intp(c.Tools.MaxDescriptionBytes, 8192)

	v.IdleTimeoutProc = dur(c.Process.IdleTimeout, 10*time.Minute)
	v.StartupTimeout = dur(c.Process.StartupTimeout, 30*time.Second)
	v.ShutdownGracePeriod = dur(c.Process.ShutdownGracePeriod, 5*time.Second)
	v.MaxProcesses = intp(c.Process.MaxProcesses, 50)
	v.DefaultCWD = c.Process.DefaultCWD
	if c.Process.EnvWhitelist == nil {
		if runtime.GOOS == "windows" {
			v.EnvWhitelist = append([]string(nil), defaultEnvWhitelistWindows...)
		} else {
			v.EnvWhitelist = append([]string(nil), defaultEnvWhitelist...)
		}
	} else {
		v.EnvWhitelist = append([]string(nil), c.Process.EnvWhitelist...)
	}
	v.MaxStderrBytes = intp(c.Process.MaxStderrBytes, 65536)

	v.MaxRedirects = intp(c.Security.SSRF.MaxRedirects, 5)
	v.DialTimeout = dur(c.Security.SSRF.DialTimeout, 10*time.Second)
	v.TLSHandshakeTimeout = dur(c.Security.SSRF.TLSHandshakeTimeout, 10*time.Second)
	v.MaxConnectionsPerHost = intp(c.Security.HTTP.MaxConnectionsPerHost, 20)
	v.MaxIdleConnections = intp(c.Security.HTTP.MaxIdleConnections, 100)
	v.IdleConnectionTimeout = dur(c.Security.HTTP.IdleConnectionTimeout, 90*time.Second)
	v.ResponseHeaderTimeout = dur(c.Security.HTTP.ResponseHeaderTimeout, 30*time.Second)
	v.AuthDrainTimeout = dur(c.Security.Reload.AuthDrainTimeout, 30*time.Second)
	v.UpstreamDrainTimeout = dur(c.Security.Reload.UpstreamDrainTimeout, 30*time.Second)
	v.CancelInflightOnAuthChange = c.Security.Reload.CancelInflightOnAuthChange

	v.LogLevel = c.Observability.Log.Level
	if v.LogLevel == "" {
		v.LogLevel = "info"
	}
	v.LogFormat = c.Observability.Log.Format
	if v.LogFormat == "" {
		v.LogFormat = "json"
	}
	v.MaxLogFieldBytes = intp(c.Observability.Log.MaxFieldBytes, 512)
	v.MetricsEnabled = boolp(c.Observability.Metrics.Enabled, true)
	v.MetricsRequireAuth = boolp(c.Observability.Metrics.RequireAuth, true)

	// ---- scalar validation ----
	if v.MaxRequestBodyBytes <= 0 {
		ps.addf("server.max_request_body_bytes: must be > 0")
	}
	if v.MaxHeaderBytes <= 0 {
		ps.addf("server.max_header_bytes: must be > 0")
	}
	if v.MaxConcurrentRequests <= 0 {
		ps.addf("server.max_concurrent_requests: must be > 0")
	}
	for name, d := range map[string]time.Duration{
		"server.read_header_timeout":             v.ReadHeaderTimeout,
		"server.read_timeout":                    v.ReadTimeout,
		"server.idle_timeout":                    v.IdleTimeout,
		"server.shutdown_timeout":                v.ShutdownTimeout,
		"process.startup_timeout":                v.StartupTimeout,
		"process.shutdown_grace_period":          v.ShutdownGracePeriod,
		"tools.list_ttl":                         v.ListTTL,
		"tools.list_timeout":                     v.ListTimeout,
		"security.ssrf.dial_timeout":             v.DialTimeout,
		"security.ssrf.tls_handshake_timeout":    v.TLSHandshakeTimeout,
		"security.http.idle_connection_timeout":  v.IdleConnectionTimeout,
		"security.http.response_header_timeout":  v.ResponseHeaderTimeout,
		"security.reload.auth_drain_timeout":     v.AuthDrainTimeout,
		"security.reload.upstream_drain_timeout": v.UpstreamDrainTimeout,
		"upstream default call_timeout":          (60 * time.Second),
	} {
		if d <= 0 {
			ps.addf("%s: must be > 0", name)
		}
	}
	if v.WriteTimeout < 0 {
		ps.addf("server.write_timeout: must be >= 0")
	} else if v.WriteTimeout > 0 {
		l.Warnings = append(l.Warnings, "server.write_timeout is > 0; long-lived SSE/stream responses may be cut off (set 0 for MCP streaming)")
	}
	if v.IdleTimeoutProc < 0 {
		ps.addf("process.idle_timeout: must be >= 0")
	}
	if v.SessionTimeout < 0 {
		ps.addf("server.session_timeout: must be >= 0")
	}
	if v.MaxProcesses <= 0 {
		ps.addf("process.max_processes: must be > 0")
	}
	if v.MaxStderrBytes <= 0 {
		ps.addf("process.max_stderr_bytes: must be > 0")
	}
	if v.MaxRedirects < 0 {
		ps.addf("security.ssrf.max_redirects: must be >= 0")
	}
	if v.MaxConnectionsPerHost <= 0 || v.MaxIdleConnections <= 0 {
		ps.addf("security.http: connection limits must be > 0")
	}
	if v.CollapseThreshold < 0 {
		ps.addf("tools.collapse_threshold: must be >= 0")
	}
	if v.SearchDefaultLimit <= 0 || v.SearchMaxLimit <= 0 || v.SearchDefaultLimit > v.SearchMaxLimit {
		ps.addf("tools.search_default_limit/search_max_limit: must be > 0 and default <= max")
	}
	if v.MaxToolsPerUpstream <= 0 || v.MaxSchemaBytes <= 0 || v.MaxCallResultBytes <= 0 ||
		v.MaxFindQueryBytes <= 0 || v.MaxFindKeys <= 0 || v.MaxDescriptionBytes <= 0 {
		ps.addf("tools: size/count limits must be > 0")
	}
	if v.LogLevel != "debug" && v.LogLevel != "info" && v.LogLevel != "warn" && v.LogLevel != "error" {
		ps.addf("observability.log.level: invalid %q", v.LogLevel)
	}
	if v.LogFormat != "json" && v.LogFormat != "text" {
		ps.addf("observability.log.format: invalid %q", v.LogFormat)
	}
	if v.MaxLogFieldBytes <= 0 {
		ps.addf("observability.log.max_field_bytes: must be > 0")
	}

	// listen / remote gate
	host, port, splitErr := net.SplitHostPort(v.Listen)
	if splitErr != nil {
		ps.addf("server.listen: invalid host:port %q", v.Listen)
	} else {
		if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
			ps.addf("server.listen: invalid port %q", port)
		}
		if host == "" {
			host = "0.0.0.0"
		}
	}
	loopback := isLoopbackHost(host)
	// listen chooses the bind address; allow_remote is only the explicit safety
	// confirmation required for non-loopback binds (it never changes listen).
	nonLoopback := !loopback
	if v.AllowRemote && loopback {
		l.Warnings = append(l.Warnings, "server.allow_remote is true but server.listen is loopback; allow_remote only confirms a non-loopback listen and does not change the bind address")
	}
	if nonLoopback {
		if !v.AllowRemote {
			ps.addf("server.listen: non-loopback address %q requires server.allow_remote: true", v.Listen)
		}
		if !v.AuthEnabled {
			ps.addf("server.listen: non-loopback address %q requires auth.enabled: true", v.Listen)
		}
		hasEnabledToken := false
		for _, t := range c.Auth.Tokens {
			if !t.Disabled && tokenHashRe.MatchString(t.TokenHash) {
				hasEnabledToken = true
				break
			}
		}
		if !hasEnabledToken {
			ps.addf("server.listen: non-loopback address %q requires at least one enabled token", v.Listen)
		}
	}
	if !strings.HasPrefix(v.MCPPath, "/") || len(v.MCPPath) > 1 && strings.HasSuffix(v.MCPPath, "/") {
		ps.addf("server.mcp_path: must start with / and not end with /")
	}
	if strings.ContainsAny(v.MCPPath, "?#%") || strings.IndexFunc(v.MCPPath, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		ps.addf("server.mcp_path: must not contain whitespace, control characters, '?', '#' or '%%'")
	}
	switch v.MCPPath {
	case "/", "/healthz", "/readyz", "/metrics":
		ps.addf("server.mcp_path: conflicts with built-in path %q", v.MCPPath)
	}

	// allowed hosts derivation
	if len(v.AllowedHosts) == 0 {
		if host == "" || host == "0.0.0.0" || host == "::" {
			if nonLoopback {
				ps.addf("server.allowed_hosts: required when listening on all interfaces (%q)", v.Listen)
			} else {
				v.AllowedHosts = []string{"localhost", "127.0.0.1", "[::1]"}
			}
		} else if loopback {
			v.AllowedHosts = []string{"localhost", "127.0.0.1", "[::1]", host}
		} else {
			v.AllowedHosts = []string{host}
		}
	}
	for _, h := range v.AllowedHosts {
		if h == "" || strings.TrimSpace(h) != h || strings.ContainsAny(h, "* \t\r\n/\\?#") {
			ps.addf("server.allowed_hosts: invalid host %q (exact hostname or IP required; wildcard '*' and scheme/path are not supported)", h)
		}
	}
	for _, o := range v.AllowedOrigins {
		if o == "null" || o == "" {
			ps.addf("server.allowed_origins: invalid origin %q", o)
			continue
		}
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			ps.addf("server.allowed_origins: origin must be http(s)://host[:port], got %q", o)
		}
	}

	// env whitelist names
	for _, n := range v.EnvWhitelist {
		if !envNameRe.MatchString(n) {
			ps.addf("process.env_whitelist: invalid env var name %q", n)
		}
	}

	// ---- upstreams structural validation ----
	upstreamNames := map[string]bool{}
	for i := range c.Upstreams {
		u := &c.Upstreams[i]
		idx := fmt.Sprintf("upstreams[%d]", i)
		if !nameRe.MatchString(u.Name) || strings.Contains(u.Name, "__") {
			ps.addf("%s.name: invalid upstream name %q (want ^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$ without __)", idx, u.Name)
		}
		if upstreamNames[u.Name] {
			ps.addf("%s.name: duplicate upstream name %q", idx, u.Name)
		}
		upstreamNames[u.Name] = true
		switch u.Transport {
		case "stdio":
			if u.Command == "" {
				ps.addf("%s.command: required for stdio transport", idx)
			}
			if u.URL != "" || len(u.Headers) > 0 || u.AllowPrivate {
				ps.addf("%s: url/headers/allow_private are not valid for stdio transport", idx)
			}
			if u.IdleTimeout != nil && u.IdleTimeout.Duration() < 0 {
				ps.addf("%s.idle_timeout: must be >= 0", idx)
			}
		case "streamable_http", "sse":
			if u.URL == "" {
				ps.addf("%s.url: required for %s transport", idx, u.Transport)
			} else if err := validateUpstreamURL(u.URL); err != nil {
				ps.addf("%s.url: %v", idx, err)
			}
			if u.Command != "" || len(u.Args) > 0 || u.CWD != "" || len(u.Env) > 0 || len(u.EnvAllow) > 0 || u.IdleTimeout != nil || u.KeepAlive {
				ps.addf("%s: command/args/cwd/env/env_allow/idle_timeout/keep_alive are not valid for %s transport", idx, u.Transport)
			}
		default:
			ps.addf("%s.transport: invalid value %q (stdio|streamable_http|sse)", idx, u.Transport)
		}
		if u.ListTimeout != nil && u.ListTimeout.Duration() <= 0 {
			ps.addf("%s.list_timeout: must be > 0", idx)
		}
		if u.StartupTimeout != nil && u.StartupTimeout.Duration() <= 0 {
			ps.addf("%s.startup_timeout: must be > 0", idx)
		}
		if u.Transport == "stdio" && u.KeepAlive && u.IdleTimeout != nil && u.IdleTimeout.Duration() > 0 {
			l.Warnings = append(l.Warnings, fmt.Sprintf("%s.idle_timeout is ignored because keep_alive is true", idx))
		}
		if u.Isolation != "" && u.Isolation != "shared" && u.Isolation != "per_profile" {
			ps.addf("%s.isolation: invalid value %q (shared|per_profile)", idx, u.Isolation)
		}
		if u.MaxConcurrency < 0 {
			ps.addf("%s.max_concurrency: must be >= 0", idx)
		}
		if u.CallTimeout != nil && u.CallTimeout.Duration() <= 0 {
			ps.addf("%s.call_timeout: must be > 0", idx)
		}
		if u.MaxTools != nil && *u.MaxTools <= 0 {
			ps.addf("%s.max_tools: must be > 0", idx)
		}
		for _, n := range u.EnvAllow {
			if !envNameRe.MatchString(n) {
				ps.addf("%s.env_allow: invalid env var name %q", idx, n)
			}
		}
		for k := range u.Env {
			if !envNameRe.MatchString(k) {
				ps.addf("%s.env: invalid env var name %q", idx, k)
			}
		}
		for k := range u.Headers {
			if !headerNameRe.MatchString(k) {
				ps.addf("%s.headers: invalid header name %q", idx, k)
			}
		}
	}

	if len(c.Auth.Tokens) > 256 {
		ps.addf("auth.tokens: too many tokens (%d, max 256)", len(c.Auth.Tokens))
	}
	if len(c.Profiles) > 64 {
		ps.addf("profiles: too many profiles (%d, max 64)", len(c.Profiles))
	}
	if len(c.Upstreams) > 256 {
		ps.addf("upstreams: too many upstreams (%d, max 256)", len(c.Upstreams))
	}
	// ---- profiles validation ----
	profileNames := map[string]bool{}
	for name := range c.Profiles {
		profileNames[name] = true
	}
	for name, p := range c.Profiles {
		if !longNameRe.MatchString(name) {
			ps.addf("profiles.%s: invalid profile name", name)
		}
		for _, pat := range p.AllowTools.Or([]string{"*"}) {
			if err := validatePattern(pat); err != nil {
				ps.addf("profiles.%s.allow_tools: %v", name, err)
			}
		}
		for _, pat := range p.DenyTools.Items {
			if err := validatePattern(pat); err != nil {
				ps.addf("profiles.%s.deny_tools: %v", name, err)
			}
		}
		for _, pat := range p.AlwaysLoad.Items {
			if err := validatePattern(pat); err != nil {
				ps.addf("profiles.%s.always_load: %v", name, err)
			}
		}
		for _, up := range p.AllowUpstreams.Or([]string{"*"}) {
			if up != "*" && !upstreamNames[up] {
				ps.addf("profiles.%s.allow_upstreams: unknown upstream %q", name, up)
			}
		}
		if p.Collapse.Threshold != nil && *p.Collapse.Threshold < 0 {
			ps.addf("profiles.%s.collapse.threshold: must be >= 0", name)
		}
		if p.MaxConcurrency != nil && *p.MaxConcurrency < 0 {
			ps.addf("profiles.%s.max_concurrency: must be >= 0", name)
		}
		if p.RateLimit.RequestsPerMinute < 0 {
			ps.addf("profiles.%s.rate_limit.requests_per_minute: must be >= 0", name)
		}
	}

	// ---- tokens validation ----
	tokenNames := map[string]bool{}
	for i, t := range c.Auth.Tokens {
		idx := fmt.Sprintf("auth.tokens[%d]", i)
		if !longNameRe.MatchString(t.Name) {
			ps.addf("%s.name: invalid token name %q", idx, t.Name)
		}
		if tokenNames[t.Name] {
			ps.addf("%s.name: duplicate token name %q", idx, t.Name)
		}
		tokenNames[t.Name] = true
		if t.Profile == "" {
			ps.addf("%s.profile: required", idx)
		} else if _, ok := c.Profiles[t.Profile]; !ok {
			if !(t.Profile == "default" && !v.AuthEnabled) {
				ps.addf("%s.profile: unknown profile %q", idx, t.Profile)
			}
		}
		if !tokenHashRe.MatchString(t.TokenHash) {
			ps.addf("%s.token_hash: must match sha256:<64 lowercase hex>", idx)
		} else {
			l.Tokens = append(l.Tokens, TokenEntry{
				Name:     t.Name,
				Profile:  t.Profile,
				HashHex:  strings.TrimPrefix(t.TokenHash, "sha256:"),
				Disabled: t.Disabled,
			})
		}
	}
	if v.SessionTimeout == 0 {
		l.Warnings = append(l.Warnings, "server.session_timeout is 0; idle legacy sessions will never expire")
	}
	if v.AuthEnabled {
		enabled := 0
		for _, t := range l.Tokens {
			if !t.Disabled {
				enabled++
			}
		}
		if enabled == 0 {
			l.Warnings = append(l.Warnings, "auth.enabled is true but no enabled token is configured; all requests will fail with 401")
		}
	} else {
		w := "auth.enabled is false; requests are unauthenticated and use profile \"default\" (loopback-only)"
		if len(c.Auth.Tokens) > 0 {
			w += "; configured auth.tokens are ignored"
		}
		l.Warnings = append(l.Warnings, w)
	}

	// ---- resolve profiles ----
	for name, p := range c.Profiles {
		thr := v.CollapseThreshold
		if p.Collapse.Threshold != nil {
			thr = *p.Collapse.Threshold
		}
		l.Profiles[name] = &ResolvedProfile{
			Name:              name,
			AllowUpstreams:    p.AllowUpstreams.Or([]string{"*"}),
			AllowTools:        p.AllowTools.Or([]string{"*"}),
			DenyTools:         append([]string(nil), p.DenyTools.Items...),
			CollapseEnabled:   boolp(p.Collapse.Enabled, true),
			CollapseThreshold: thr,
			AlwaysLoad:        append([]string(nil), p.AlwaysLoad.Items...),
			MaxConcurrency:    intp(p.MaxConcurrency, 8),
			RequestsPerMinute: p.RateLimit.RequestsPerMinute,
		}
	}
	if !v.AuthEnabled {
		if _, ok := l.Profiles["default"]; !ok {
			l.Profiles["default"] = &ResolvedProfile{
				Name:              "default",
				AllowUpstreams:    []string{"*"},
				AllowTools:        []string{"*"},
				CollapseEnabled:   true,
				CollapseThreshold: v.CollapseThreshold,
				MaxConcurrency:    8,
			}
		}
	}

	// ---- resolve sensitive references (only if no structural errors prevent safe iteration) ----
	for i := range c.Upstreams {
		u := &c.Upstreams[i]
		idx := fmt.Sprintf("upstreams[%d]", i)
		if u.Transport == "stdio" {
			child := map[string]string{}
			for _, name := range v.EnvWhitelist {
				if val, ok := os.LookupEnv(name); ok {
					setEnvValue(child, name, val)
				}
			}
			for _, name := range u.EnvAllow {
				if val, ok := os.LookupEnv(name); ok {
					setEnvValue(child, name, val)
				} else {
					ps.addf("%s.env_allow: env var %s is not set", idx, name)
				}
			}
			for k, raw := range u.Env {
				val, err := resolveRefs(raw)
				if err != nil {
					ps.addf("%s.env.%s: %v", idx, k, err)
					continue
				}
				if strings.ContainsRune(val, 0) {
					ps.addf("%s.env.%s: value contains NUL byte", idx, k)
					continue
				}
				setEnvValue(child, k, val)
			}
			ensureCommandDirInPath(child, u.Command)
			l.resolvedEnvs[u] = child
		}
		if u.Transport == "streamable_http" || u.Transport == "sse" {
			hdr := map[string]string{}
			for k, raw := range u.Headers {
				val, err := resolveRefs(raw)
				if err != nil {
					ps.addf("%s.headers.%s: %v", idx, k, err)
					continue
				}
				if strings.ContainsAny(val, "\r\n\x00") {
					ps.addf("%s.headers.%s: value contains forbidden control characters", idx, k)
					continue
				}
				hdr[k] = val
			}
			l.resolvedHeaders[u] = hdr
		}
	}

	if err := ps.err(); err != nil {
		return nil, err
	}

	// deterministic error ordering already; sort warnings for stability
	sort.Strings(l.Warnings)
	return l, nil
}

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil {
		return false
	}
	return addr.IsLoopback()
}

func validateUpstreamURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("scheme must be http or https, got %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("userinfo is not allowed in upstream url")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("url must include a host")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("invalid port %q", p)
		}
	}
	if u.Fragment != "" {
		return errors.New("url must not include a fragment")
	}
	return nil
}

func validatePattern(p string) error {
	if p == "" {
		return errors.New("pattern must not be empty")
	}
	if !isValidUTF8(p) {
		return errors.New("pattern contains invalid UTF-8")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return errors.New("pattern contains control characters")
		}
	}
	return nil
}

func isValidUTF8(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			// could be legitimate replacement char; only flag invalid bytes via RuneError check
		}
	}
	return strings.ToValidUTF8(s, "\uFFFD") == s
}

// envLookupKey returns the existing key matching name. On Windows environment
// variable names are case-insensitive, so "PATH" and "Path" must collapse to
// the same entry (explicit env overrides must not be shadowed by an inherited
// casing variant).
func envLookupKey(env map[string]string, name string, windows bool) string {
	if _, ok := env[name]; ok {
		return name
	}
	if windows {
		for k := range env {
			if strings.EqualFold(k, name) {
				return k
			}
		}
	}
	return name
}

func setEnvValue(env map[string]string, name, value string) {
	setEnvValueOS(env, name, value, runtime.GOOS == "windows")
}

func setEnvValueOS(env map[string]string, name, value string, windows bool) {
	key := envLookupKey(env, name, windows)
	env[key] = value
}

// ensureCommandDirInPath appends the configured command's directory to the
// child PATH when command is given as a path (absolute or containing a
// separator). This lets script launchers like npx/npx.cmd find their sibling
// node/python runtime even when mcp-hub runs under a service manager with a
// minimal PATH (Windows SCM LocalSystem / systemd). Symlinks are resolved to
// the real target (falling back to the absolute path if unresolved), relative
// paths are resolved against mcp-hub's process working directory, and the
// directory is appended (never prepended) so existing PATH order wins. Explicit
// env.PATH order is preserved; an explicitly empty PATH is left empty. Bare
// command names are resolved via PATH and therefore do not need adjustment.
func ensureCommandDirInPath(env map[string]string, command string) {
	if command == "" || !strings.ContainsAny(command, `/\`) {
		return
	}
	abs, err := filepath.Abs(command)
	if err != nil {
		return
	}
	key := envLookupKey(env, "PATH", runtime.GOOS == "windows")
	if cur, ok := env[key]; ok && cur == "" {
		// Respect an explicitly empty PATH.
		return
	}
	dirs := commandPathDirs(abs)
	if len(dirs) == 0 {
		return
	}
	entries := filepath.SplitList(env[key])
	exists := func(dir string) bool {
		for _, p := range entries {
			if p == "" {
				continue
			}
			cp := filepath.Clean(p)
			same := cp == dir
			if runtime.GOOS == "windows" {
				same = strings.EqualFold(cp, dir)
			}
			if same {
				return true
			}
		}
		return false
	}
	changed := false
	for _, d := range dirs {
		if d == "" || exists(d) {
			continue
		}
		entries = append(entries, d)
		changed = true
	}
	if changed {
		env[key] = strings.Join(entries, string(os.PathListSeparator))
	}
}

// commandPathDirs returns the directory of the configured command followed by
// directories discovered while following a symlink chain. Adding both the
// original path directory (e.g. /usr/bin/npx -> /usr/lib/node_modules/npm/bin/
// npx-cli.js, where node lives in /usr/bin) and intermediate target directories
// (e.g. ~/bin/npx -> /opt/node/bin/npx, where node lives in /opt/node/bin)
// covers standard Node/npm installs as well as user-created symlinks.
func commandPathDirs(abs string) []string {
	var dirs []string
	add := func(d string) {
		if d == "" || d == "." {
			return
		}
		d = filepath.Clean(d)
		if filepath.Dir(d) == d {
			return
		}
		for _, x := range dirs {
			if x == d {
				return
			}
		}
		dirs = append(dirs, d)
	}
	add(filepath.Dir(abs))
	cur := abs
	for depth := 0; depth < 16; depth++ {
		fi, err := os.Lstat(cur)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		target, err := os.Readlink(cur)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(cur), target)
		}
		target = filepath.Clean(target)
		add(filepath.Dir(target))
		cur = target
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		add(filepath.Dir(real))
	}
	return dirs
}

// resolveRefs expands ${ENV:NAME} and ${FILE:path}; unknown/malformed references fail.
func resolveRefs(raw string) (string, error) {
	if !strings.Contains(raw, "${") {
		return raw, nil
	}
	var out strings.Builder
	rest := raw
	for {
		loc := refRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			if strings.Contains(rest, "${") {
				return "", errors.New("malformed or unsupported reference (only ${ENV:NAME} and ${FILE:path} are allowed)")
			}
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:loc[0]])
		kind := rest[loc[2]:loc[3]]
		arg := rest[loc[4]:loc[5]]
		switch kind {
		case "ENV":
			if !envNameRe.MatchString(arg) {
				return "", fmt.Errorf("invalid env reference name %q", arg)
			}
			val, ok := os.LookupEnv(arg)
			if !ok {
				return "", fmt.Errorf("unresolved reference ${ENV:%s}", arg)
			}
			out.WriteString(val)
		case "FILE":
			val, err := readRefFile(arg)
			if err != nil {
				return "", fmt.Errorf("reference ${FILE:%s}: %w", arg, err)
			}
			out.WriteString(val)
		}
		rest = rest[loc[1]:]
	}
	return out.String(), nil
}

func readRefFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty path")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if st.Size() > maxRefFileBytes {
		return "", fmt.Errorf("file too large (%d bytes, max %d)", st.Size(), maxRefFileBytes)
	}
	// Bound the read even for files whose reported size is 0 (e.g. /proc).
	data, err := io.ReadAll(io.LimitReader(f, maxRefFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxRefFileBytes {
		return "", fmt.Errorf("file too large (max %d bytes)", maxRefFileBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("file contains NUL byte")
	}
	s := string(data)
	s = strings.TrimSuffix(s, "\r\n")
	s = strings.TrimSuffix(s, "\n")
	return s, nil
}
