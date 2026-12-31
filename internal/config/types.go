// Package config defines mcp-hub configuration schema, strict YAML parsing,
// validation, sensitive reference resolution and immutable snapshots.
package config

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration with YAML string support (e.g. "30s", "10m").
type Duration time.Duration

func (d Duration) Duration() time.Duration { return time.Duration(d) }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("duration must be a string, got %s", n.ShortTag())
	}
	if n.Tag == "!!null" || strings.TrimSpace(n.Value) == "" {
		return errors.New("duration must not be empty")
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", n.Value, err)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

func dur(p *Duration, def time.Duration) time.Duration {
	if p == nil {
		return def
	}
	return p.Duration()
}

// StringList distinguishes an omitted YAML field from an explicit empty list.
type StringList struct {
	Set   bool
	Items []string
}

func (s *StringList) UnmarshalYAML(n *yaml.Node) error {
	s.Set = true
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		s.Items = nil
		return nil
	}
	var arr []string
	if err := n.Decode(&arr); err != nil {
		return fmt.Errorf("expected list of strings: %w", err)
	}
	s.Items = arr
	return nil
}

func (s StringList) Or(def []string) []string {
	if !s.Set {
		return def
	}
	return s.Items
}

type Config struct {
	Version       int                      `yaml:"version"`
	Server        ServerConfig             `yaml:"server"`
	Auth          AuthConfig               `yaml:"auth"`
	Profiles      map[string]ProfileConfig `yaml:"profiles"`
	Tools         ToolsConfig              `yaml:"tools"`
	Process       ProcessConfig            `yaml:"process"`
	Security      SecurityConfig           `yaml:"security"`
	Observability ObservabilityConfig      `yaml:"observability"`
	Upstreams     []UpstreamConfig         `yaml:"upstreams"`
}

type ServerConfig struct {
	Listen                string    `yaml:"listen"`
	MCPPath               string    `yaml:"mcp_path"`
	AllowRemote           bool      `yaml:"allow_remote"`
	AllowedHosts          []string  `yaml:"allowed_hosts"`
	AllowedOrigins        []string  `yaml:"allowed_origins"`
	MaxRequestBodyBytes   *int64    `yaml:"max_request_body_bytes"`
	MaxHeaderBytes        *int      `yaml:"max_header_bytes"`
	MaxConcurrentRequests *int      `yaml:"max_concurrent_requests"`
	ReadHeaderTimeout     *Duration `yaml:"read_header_timeout"`
	ReadTimeout           *Duration `yaml:"read_timeout"`
	WriteTimeout          *Duration `yaml:"write_timeout"`
	IdleTimeout           *Duration `yaml:"idle_timeout"`
	ShutdownTimeout       *Duration `yaml:"shutdown_timeout"`
	SessionTimeout        *Duration `yaml:"session_timeout"`
}

type AuthConfig struct {
	Enabled *bool         `yaml:"enabled"`
	Tokens  []TokenConfig `yaml:"tokens"`
}

type TokenConfig struct {
	Name      string `yaml:"name"`
	Profile   string `yaml:"profile"`
	TokenHash string `yaml:"token_hash"`
	Disabled  bool   `yaml:"disabled"`
}

type ProfileConfig struct {
	AllowUpstreams StringList      `yaml:"allow_upstreams"`
	AllowTools     StringList      `yaml:"allow_tools"`
	DenyTools      StringList      `yaml:"deny_tools"`
	Collapse       CollapseConfig  `yaml:"collapse"`
	AlwaysLoad     StringList      `yaml:"always_load"`
	MaxConcurrency *int            `yaml:"max_concurrency"`
	RateLimit      RateLimitConfig `yaml:"rate_limit"`
}

type CollapseConfig struct {
	Enabled   *bool `yaml:"enabled"`
	Threshold *int  `yaml:"threshold"`
}

type RateLimitConfig struct {
	RequestsPerMinute int `yaml:"requests_per_minute"`
}

type ToolsConfig struct {
	CollapseThreshold    *int      `yaml:"collapse_threshold"`
	SearchDefaultLimit   *int      `yaml:"search_default_limit"`
	SearchMaxLimit       *int      `yaml:"search_max_limit"`
	AlwaysLoadVendorMeta bool      `yaml:"always_load_vendor_meta"`
	ValidateArguments    *bool     `yaml:"validate_arguments"`
	ListTTL              *Duration `yaml:"list_ttl"`
	ListTimeout          *Duration `yaml:"list_timeout"`
	MaxToolsPerUpstream  *int      `yaml:"max_tools_per_upstream"`
	MaxSchemaBytes       *int      `yaml:"max_schema_bytes"`
	MaxCallResultBytes   *int64    `yaml:"max_call_result_bytes"`
	MaxFindQueryBytes    *int      `yaml:"max_find_query_bytes"`
	MaxFindKeys          *int      `yaml:"max_find_keys"`
	MaxDescriptionBytes  *int      `yaml:"max_description_bytes"`
}

type ProcessConfig struct {
	IdleTimeout         *Duration `yaml:"idle_timeout"`
	StartupTimeout      *Duration `yaml:"startup_timeout"`
	ShutdownGracePeriod *Duration `yaml:"shutdown_grace_period"`
	MaxProcesses        *int      `yaml:"max_processes"`
	DefaultCWD          string    `yaml:"default_cwd"`
	EnvWhitelist        []string  `yaml:"env_whitelist"`
	MaxStderrBytes      *int      `yaml:"max_stderr_bytes"`
}

type SecurityConfig struct {
	SSRF   SSRFConfig     `yaml:"ssrf"`
	HTTP   HTTPPoolConfig `yaml:"http"`
	Reload ReloadConfig   `yaml:"reload"`
}

type SSRFConfig struct {
	MaxRedirects        *int      `yaml:"max_redirects"`
	DialTimeout         *Duration `yaml:"dial_timeout"`
	TLSHandshakeTimeout *Duration `yaml:"tls_handshake_timeout"`
}

type HTTPPoolConfig struct {
	MaxConnectionsPerHost *int      `yaml:"max_connections_per_host"`
	MaxIdleConnections    *int      `yaml:"max_idle_connections"`
	IdleConnectionTimeout *Duration `yaml:"idle_connection_timeout"`
	ResponseHeaderTimeout *Duration `yaml:"response_header_timeout"`
}

type ReloadConfig struct {
	AuthDrainTimeout           *Duration `yaml:"auth_drain_timeout"`
	UpstreamDrainTimeout       *Duration `yaml:"upstream_drain_timeout"`
	CancelInflightOnAuthChange bool      `yaml:"cancel_inflight_on_auth_change"`
}

type ObservabilityConfig struct {
	Log     LogConfig     `yaml:"log"`
	Metrics MetricsConfig `yaml:"metrics"`
}

type LogConfig struct {
	Level         string `yaml:"level"`
	Format        string `yaml:"format"`
	MaxFieldBytes *int   `yaml:"max_field_bytes"`
}

type MetricsConfig struct {
	Enabled     *bool `yaml:"enabled"`
	RequireAuth *bool `yaml:"require_auth"`
}

type UpstreamConfig struct {
	Name           string    `yaml:"name"`
	Transport      string    `yaml:"transport"`
	Enabled        *bool     `yaml:"enabled"`
	Critical       bool      `yaml:"critical"`
	Isolation      string    `yaml:"isolation"`
	CallTimeout    *Duration `yaml:"call_timeout"`
	ListTimeout    *Duration `yaml:"list_timeout"`
	StartupTimeout *Duration `yaml:"startup_timeout"`
	MaxConcurrency int       `yaml:"max_concurrency"`
	MaxTools       *int      `yaml:"max_tools"`
	// stdio
	Command     string            `yaml:"command"`
	Args        []string          `yaml:"args"`
	CWD         string            `yaml:"cwd"`
	Env         map[string]string `yaml:"env"`
	EnvAllow    []string          `yaml:"env_allow"`
	IdleTimeout *Duration         `yaml:"idle_timeout"`
	KeepAlive   bool              `yaml:"keep_alive"`
	// http / sse
	URL          string            `yaml:"url"`
	Headers      map[string]string `yaml:"headers"`
	AllowPrivate bool              `yaml:"allow_private"`
}

// ResolvedProfile is the runtime form of a profile after defaults are applied.
type ResolvedProfile struct {
	Name              string
	AllowUpstreams    []string
	AllowTools        []string
	DenyTools         []string
	CollapseEnabled   bool
	CollapseThreshold int
	AlwaysLoad        []string
	MaxConcurrency    int
	RequestsPerMinute int
}

// TokenEntry is a validated token entry.
type TokenEntry struct {
	Name     string
	Profile  string
	HashHex  string // lowercase 64 hex without prefix
	Disabled bool
}

// Loaded is a fully validated, defaulted and resolved configuration.
type Loaded struct {
	Config   *Config
	Profiles map[string]*ResolvedProfile
	Tokens   []TokenEntry
	Warnings []string
	// Resolved helpers (convenience, derived from Config + defaults)
	Vals Values

	resolvedEnvs    map[*UpstreamConfig]map[string]string
	resolvedHeaders map[*UpstreamConfig]map[string]string
}

// Values exposes resolved effective values, avoiding pointer dereferences in callers.
type Values struct {
	// server
	Listen                string
	MCPPath               string
	MaxRequestBodyBytes   int64
	MaxHeaderBytes        int
	MaxConcurrentRequests int
	ReadHeaderTimeout     time.Duration
	ReadTimeout           time.Duration
	WriteTimeout          time.Duration
	IdleTimeout           time.Duration
	ShutdownTimeout       time.Duration
	SessionTimeout        time.Duration
	AllowedHosts          []string
	AllowedOrigins        []string
	AllowRemote           bool
	AuthEnabled           bool
	// tools
	CollapseThreshold    int
	SearchDefaultLimit   int
	SearchMaxLimit       int
	AlwaysLoadVendorMeta bool
	ValidateArguments    bool
	ListTTL              time.Duration
	ListTimeout          time.Duration
	MaxToolsPerUpstream  int
	MaxSchemaBytes       int
	MaxCallResultBytes   int64
	MaxFindQueryBytes    int
	MaxFindKeys          int
	MaxDescriptionBytes  int
	// process
	IdleTimeoutProc     time.Duration
	StartupTimeout      time.Duration
	ShutdownGracePeriod time.Duration
	MaxProcesses        int
	DefaultCWD          string
	EnvWhitelist        []string
	MaxStderrBytes      int
	// security
	MaxRedirects               int
	DialTimeout                time.Duration
	TLSHandshakeTimeout        time.Duration
	MaxConnectionsPerHost      int
	MaxIdleConnections         int
	IdleConnectionTimeout      time.Duration
	ResponseHeaderTimeout      time.Duration
	AuthDrainTimeout           time.Duration
	UpstreamDrainTimeout       time.Duration
	CancelInflightOnAuthChange bool
	// observability
	LogLevel           string
	LogFormat          string
	MaxLogFieldBytes   int
	MetricsEnabled     bool
	MetricsRequireAuth bool
}

func (c *Config) upstreamEnabled(u *UpstreamConfig) bool {
	if u.Enabled == nil {
		return true
	}
	return *u.Enabled
}

func (c *Config) authEnabled() bool {
	if c.Auth.Enabled == nil {
		return true
	}
	return *c.Auth.Enabled
}

func boolp(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func intp(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func int64p(p *int64, def int64) int64 {
	if p == nil {
		return def
	}
	return *p
}

// Upstreams returns resolved per-upstream effective timeouts etc.
func (l *Loaded) Upstreams() []EffectiveUpstream {
	out := make([]EffectiveUpstream, 0, len(l.Config.Upstreams))
	seen := map[string]bool{}
	for i := range l.Config.Upstreams {
		u := &l.Config.Upstreams[i]
		if seen[u.Name] {
			continue
		}
		seen[u.Name] = true
		eu := EffectiveUpstream{
			Config:         u,
			Enabled:        boolp(u.Enabled, true),
			Isolation:      u.Isolation,
			CallTimeout:    dur(u.CallTimeout, 60*time.Second),
			ListTimeout:    dur(u.ListTimeout, l.Vals.ListTimeout),
			StartupTimeout: dur(u.StartupTimeout, l.Vals.StartupTimeout),
			MaxConcurrency: u.MaxConcurrency,
			MaxTools:       intp(u.MaxTools, l.Vals.MaxToolsPerUpstream),
		}
		if eu.Isolation == "" {
			eu.Isolation = "shared"
		}
		eu.Headers = l.resolvedHeaders[u]
		if u.Transport == "stdio" {
			eu.IdleTimeout = dur(u.IdleTimeout, l.Vals.IdleTimeoutProc)
			eu.KeepAlive = u.KeepAlive
			eu.StdioEnv = l.resolvedEnvs[u]
		}
		out = append(out, eu)
	}
	return out
}

// EffectiveUpstream is an upstream config with defaults resolved.
type EffectiveUpstream struct {
	Config         *UpstreamConfig
	Enabled        bool
	Isolation      string
	CallTimeout    time.Duration
	ListTimeout    time.Duration
	StartupTimeout time.Duration
	MaxConcurrency int
	MaxTools       int
	IdleTimeout    time.Duration
	KeepAlive      bool
	StdioEnv       map[string]string // fully resolved child environment
	Headers        map[string]string // fully resolved HTTP headers
}
