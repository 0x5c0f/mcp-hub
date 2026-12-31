package upstream

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/registry"
)

type instanceSpec struct {
	Transport      string
	URL            string
	Headers        map[string]string
	Path           string
	Args           []string
	Dir            string
	Env            []string
	EnvMap         map[string]string
	AllowPrivate   bool
	Isolation      string
	Scope          string
	Label          string // primary upstream name for logging/metrics
	Vals           config.Values
	StartupTimeout int64 // nanoseconds (copied via config)
	IdleTimeout    int64
	KeepAlive      bool
	CallTimeout    int64
	ListTimeout    int64
	MaxConcurrency int
	MaxTools       int
	Grace          int64
	MaxStderrBytes int
	StdioEnvList   []string // sorted K=V for key/launch
}

func (s *instanceSpec) isStdio() bool { return s.Transport == "stdio" }

// computeInstanceKey builds a stable hash of runtime launch configuration.
func computeInstanceKey(eff config.EffectiveUpstream, scope string, vals config.Values) string {
	u := eff.Config
	type keyStruct struct {
		Transport    string   `json:"t"`
		Command      string   `json:"cmd,omitempty"`
		Args         []string `json:"args,omitempty"`
		Cwd          string   `json:"cwd,omitempty"`
		EnvHash      string   `json:"env,omitempty"`
		URL          string   `json:"url,omitempty"`
		HeadersHash  string   `json:"hdr,omitempty"`
		AllowPrivate bool     `json:"ap,omitempty"`
		Scope        string   `json:"scope"`
		SecurityHash string   `json:"sec,omitempty"`
		Grace        int64    `json:"grace,omitempty"`
		MaxStderr    int      `json:"stderr,omitempty"`
	}
	ks := keyStruct{Transport: u.Transport, Scope: scope}
	switch u.Transport {
	case "stdio":
		ks.Command = resolveCommand(u.Command, eff.StdioEnv)
		ks.Args = append([]string(nil), u.Args...)
		ks.Cwd = resolveCWD(u.CWD, vals)
		ks.EnvHash = hashEnv(eff.StdioEnv)
		ks.Grace = int64(vals.ShutdownGracePeriod)
		ks.MaxStderr = vals.MaxStderrBytes
	case "streamable_http", "sse":
		ks.URL = normalizeURLKey(u.URL)
		ks.HeadersHash = hashMap(eff.Headers)
		ks.AllowPrivate = u.AllowPrivate
		ks.SecurityHash = securityPolicyKey(vals)
	default:
		ks.URL = u.URL
	}
	b, _ := json.Marshal(ks)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// securityPolicyKey hashes the HTTP/SSE security and connection-pool policy.
// Including it in the launch key makes security.* changes take effect on the
// next reload by forcing those instances to be recreated with the new policy.
func securityPolicyKey(vals config.Values) string {
	type pol struct {
		MaxRedirects          int   `json:"mr"`
		DialTimeout           int64 `json:"dt"`
		TLSHandshakeTimeout   int64 `json:"tt"`
		MaxConnectionsPerHost int   `json:"mc"`
		MaxIdleConnections    int   `json:"mi"`
		IdleConnectionTimeout int64 `json:"it"`
		ResponseHeaderTimeout int64 `json:"rh"`
	}
	b, _ := json.Marshal(pol{
		MaxRedirects:          vals.MaxRedirects,
		DialTimeout:           int64(vals.DialTimeout),
		TLSHandshakeTimeout:   int64(vals.TLSHandshakeTimeout),
		MaxConnectionsPerHost: vals.MaxConnectionsPerHost,
		MaxIdleConnections:    vals.MaxIdleConnections,
		IdleConnectionTimeout: int64(vals.IdleConnectionTimeout),
		ResponseHeaderTimeout: int64(vals.ResponseHeaderTimeout),
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// instancePolicyKey hashes per-upstream settings that affect the shared
// Instance runtime (timeouts, concurrency semaphore, keep_alive, tool cap).
// It is used only to avoid sharing an instance between two upstream entries
// whose launch config matches but whose instance-level policies differ.
func instancePolicyKey(eff config.EffectiveUpstream) string {
	type pol struct {
		ListTimeout    int64 `json:"lt"`
		StartupTimeout int64 `json:"st"`
		IdleTimeout    int64 `json:"it"`
		KeepAlive      bool  `json:"ka"`
		MaxConcurrency int   `json:"mc"`
		MaxTools       int   `json:"mt"`
	}
	b, _ := json.Marshal(pol{
		ListTimeout:    int64(eff.ListTimeout),
		StartupTimeout: int64(eff.StartupTimeout),
		IdleTimeout:    int64(eff.IdleTimeout),
		KeepAlive:      eff.KeepAlive,
		MaxConcurrency: eff.MaxConcurrency,
		MaxTools:       eff.MaxTools,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func derivePolicyInstanceKey(baseKey, policyKey string) string {
	sum := sha256.Sum256([]byte(baseKey + "|policy|" + policyKey))
	return hex.EncodeToString(sum[:])
}

func envValue(env map[string]string, name string) (string, bool) {
	if v, ok := env[name]; ok {
		return v, true
	}
	if runtime.GOOS == "windows" {
		for k, v := range env {
			if strings.EqualFold(k, name) {
				return v, true
			}
		}
	}
	return "", false
}

func resolveCommand(cmd string, env map[string]string) string {
	if cmd == "" {
		return ""
	}
	if strings.ContainsAny(cmd, `/\`) {
		abs, err := filepath.Abs(cmd)
		if err != nil {
			return cmd
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			return real
		}
		return abs
	}
	pathVal, _ := envValue(env, "PATH")
	return lookPathInEnv(cmd, pathVal)
}

func resolveCWD(cwd string, vals config.Values) string {
	if cwd == "" {
		if vals.DefaultCWD != "" {
			cwd = vals.DefaultCWD
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			cwd = home
		} else {
			cwd = "."
		}
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return cwd
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	return abs
}

func hashEnv(env map[string]string) string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(env[k]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(strings.ToLower(k)))
		h.Write([]byte{0})
		h.Write([]byte(m[k]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalizeURLKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	// Keep query as-is; whole JSON is hashed.
	u.RawFragment = ""
	return u.String()
}

func buildSpec(eff config.EffectiveUpstream, profile, scope, label string, vals config.Values) *instanceSpec {
	u := eff.Config
	sp := &instanceSpec{
		Transport:      u.Transport,
		URL:            u.URL,
		Headers:        eff.Headers,
		AllowPrivate:   u.AllowPrivate,
		Isolation:      eff.Isolation,
		Scope:          scope,
		Label:          label,
		Vals:           vals,
		StartupTimeout: int64(eff.StartupTimeout),
		IdleTimeout:    int64(eff.IdleTimeout),
		KeepAlive:      eff.KeepAlive,
		CallTimeout:    int64(eff.CallTimeout),
		ListTimeout:    int64(eff.ListTimeout),
		MaxConcurrency: eff.MaxConcurrency,
		MaxTools:       eff.MaxTools,
		Grace:          int64(vals.ShutdownGracePeriod),
		MaxStderrBytes: vals.MaxStderrBytes,
	}
	if u.Transport == "stdio" {
		sp.EnvMap = eff.StdioEnv
		sp.Path = resolveCommand(u.Command, eff.StdioEnv)
		sp.Args = append([]string(nil), u.Args...)
		sp.Dir = resolveCWD(u.CWD, vals)
		sp.Env = make([]string, 0, len(eff.StdioEnv))
		keys := make([]string, 0, len(eff.StdioEnv))
		for k := range eff.StdioEnv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sp.Env = append(sp.Env, k+"="+eff.StdioEnv[k])
		}
	}
	return sp
}

var _ = registry.Scope
