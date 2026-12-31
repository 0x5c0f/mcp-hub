package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultsAndValidConfig(t *testing.T) {
	cfg := `
version: 1
profiles:
  default:
    allow_upstreams: ["*"]
auth:
  enabled: false
upstreams:
  - name: fs
    transport: stdio
    command: /bin/echo
`
	l, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if l.Vals.Listen != "127.0.0.1:8080" || l.Vals.MCPPath != "/mcp" {
		t.Fatalf("defaults: %+v", l.Vals)
	}
	if l.Vals.CollapseThreshold != 10 || l.Vals.SearchDefaultLimit != 5 || l.Vals.MaxProcesses != 50 {
		t.Fatalf("tool defaults wrong: %+v", l.Vals)
	}
	if l.Vals.ListTTL != 5*time.Minute || l.Vals.IdleTimeoutProc != 10*time.Minute || l.Vals.ShutdownGracePeriod != 5*time.Second {
		t.Fatalf("duration defaults wrong")
	}
	if l.Vals.MaxRequestBodyBytes != 1048576 || l.Vals.MaxConcurrentRequests != 256 || l.Vals.MaxSchemaBytes != 262144 {
		t.Fatalf("limit defaults wrong")
	}
	if l.Vals.ReadTimeout != 30*time.Second || l.Vals.SessionTimeout != 30*time.Minute || l.Vals.MaxRedirects != 5 {
		t.Fatalf("server/security defaults wrong")
	}
	if len(l.Vals.AllowedHosts) == 0 || l.Vals.AllowedHosts[0] != "localhost" {
		t.Fatalf("allowed hosts default: %v", l.Vals.AllowedHosts)
	}
	if l.Vals.LogLevel != "info" || l.Vals.LogFormat != "json" {
		t.Fatalf("log defaults wrong")
	}
	up := l.Upstreams()[0]
	if !up.Enabled || up.CallTimeout != 60*time.Second || up.ListTimeout != 30*time.Second {
		t.Fatalf("upstream defaults wrong: %+v", up)
	}
	// non-stdio commands don't include host env; whitelist values copied when present
	if _, ok := up.StdioEnv["PATH"]; !ok && os.Getenv("PATH") != "" {
		t.Fatalf("PATH should be inherited by default whitelist")
	}
}

func TestVersionRequiredAndUnknownFields(t *testing.T) {
	if _, err := Parse([]byte("server:\n  listen: 127.0.0.1:8080\n")); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("expected version error, got %v", err)
	}
	cfg := "version: 1\nunknown_field: true\n"
	if _, err := Parse([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "unknown_field") {
		t.Fatalf("expected unknown field error, got %v", err)
	}
	if _, err := Parse([]byte("version: 2\n")); err == nil || !strings.Contains(err.Error(), "unsupported version") {
		t.Fatalf("expected unsupported version, got %v", err)
	}
}

func TestRemoteListenGate(t *testing.T) {
	base := `
version: 1
server:
  listen: "0.0.0.0:8080"
`
	if _, err := Parse([]byte(base + "auth:\n  enabled: true\n  tokens: []\n")); err == nil {
		t.Fatal("expected remote gate errors")
	}
	// allow_remote + auth + token required
	good := base + `
  allow_remote: true
  allowed_hosts: ["hub.example"]
auth:
  enabled: true
  tokens:
    - name: t1
      profile: default
      token_hash: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
profiles:
  default: {}
`
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("expected valid remote config: %v", err)
	}
	// auth disabled loopback is ok
	loop := "version: 1\nauth:\n  enabled: false\n"
	if _, err := Parse([]byte(loop)); err != nil {
		t.Fatalf("loopback auth disabled should pass: %v", err)
	}
	// non-loopback auth disabled fails
	bad := "version: 1\nserver:\n  listen: \"192.168.1.5:8080\"\n  allow_remote: true\nauth:\n  enabled: false\n"
	if _, err := Parse([]byte(bad)); err == nil {
		t.Fatal("expected failure for non-loopback auth disabled")
	}
}

func TestReferenceResolution(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte("file-secret\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_TEST_TOKEN", "env-secret")
	cfg := `
version: 1
auth:
  enabled: false
upstreams:
  - name: up
    transport: streamable_http
    url: "https://example.com/mcp"
    headers:
      Authorization: "Bearer ${ENV:MCP_TEST_TOKEN}"
      X-File: "${FILE:` + secretFile + `}"
`
	l, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	h := l.Upstreams()[0].Headers
	if h["Authorization"] != "Bearer env-secret" {
		t.Fatalf("env ref: %q", h["Authorization"])
	}
	if h["X-File"] != "file-secret" {
		t.Fatalf("file ref: %q", h["X-File"])
	}
	// missing env
	bad := strings.ReplaceAll(cfg, "MCP_TEST_TOKEN", "MCP_TEST_MISSING_TOKEN")
	if _, err := Parse([]byte(bad)); err == nil || !strings.Contains(err.Error(), "unresolved reference") {
		t.Fatalf("expected unresolved reference, got %v", err)
	}
	// malformed reference
	bad2 := strings.ReplaceAll(cfg, "${ENV:MCP_TEST_TOKEN}", "${BOGUS:x}")
	if _, err := Parse([]byte(bad2)); err == nil {
		t.Fatalf("expected malformed reference error")
	}
}

func TestValidationRules(t *testing.T) {
	cases := map[string]string{
		"invalid upstream name":  "version: 1\nupstreams:\n  - name: bad__name\n    transport: stdio\n    command: /bin/true\n",
		"duplicate upstream":     "version: 1\nupstreams:\n  - name: a\n    transport: stdio\n    command: /bin/true\n  - name: a\n    transport: stdio\n    command: /bin/true\n",
		"stdio with url":         "version: 1\nupstreams:\n  - name: a\n    transport: stdio\n    command: /bin/true\n    url: http://x/mcp\n",
		"http without url":       "version: 1\nupstreams:\n  - name: a\n    transport: streamable_http\n",
		"http bad scheme":        "version: 1\nupstreams:\n  - name: a\n    transport: streamable_http\n    url: ftp://example.com/mcp\n",
		"http userinfo":          "version: 1\nupstreams:\n  - name: a\n    transport: streamable_http\n    url: http://user:pw@example.com/mcp\n",
		"unknown profile":        "version: 1\nauth:\n  enabled: true\n  tokens:\n    - name: t\n      profile: nope\n      token_hash: \"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"\n",
		"bad token hash":         "version: 1\nauth:\n  enabled: false\n  tokens:\n    - name: t\n      profile: default\n      token_hash: \"plaintext\"\n",
		"unknown allow_upstream": "version: 1\nauth:\n  enabled: false\nprofiles:\n  default:\n    allow_upstreams: [\"missing\"]\n",
		"invalid duration":       "version: 1\nserver:\n  read_timeout: nonsense\n",
		"negative threshold":     "version: 1\ntools:\n  collapse_threshold: -1\n",
		"bad mcp path":           "version: 1\nserver:\n  mcp_path: metrics\n",
	}
	for name, cfg := range cases {
		if _, err := Parse([]byte(cfg)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestProfileDefaultsAndEmptyListSemantics(t *testing.T) {
	cfg := `
version: 1
auth:
  enabled: false
profiles:
  default:
    allow_upstreams: []
    allow_tools: []
  other:
    allow_tools: ["x__*"]
upstreams:
  - name: a
    transport: stdio
    command: /bin/true
`
	l, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	d := l.Profiles["default"]
	if d.AllowUpstreams == nil || len(d.AllowUpstreams) != 0 {
		t.Fatalf("explicit empty allow_upstreams should stay empty: %#v", d.AllowUpstreams)
	}
	if len(d.AllowTools) != 0 {
		t.Fatalf("explicit empty allow_tools should stay empty: %#v", d.AllowTools)
	}
	if d.CollapseThreshold != 10 || !d.CollapseEnabled || d.MaxConcurrency != 8 {
		t.Fatalf("profile defaults wrong: %+v", d)
	}
	o := l.Profiles["other"]
	if len(o.AllowUpstreams) != 1 || o.AllowUpstreams[0] != "*" {
		t.Fatalf("omitted allow_upstreams should default to *: %v", o.AllowUpstreams)
	}
}

func TestWhitelistDoesNotInheritArbitraryEnv(t *testing.T) {
	t.Setenv("SECRET_HOST_VAR", "topsecret")
	cfg := `
version: 1
auth:
  enabled: false
upstreams:
  - name: a
    transport: stdio
    command: /bin/true
`
	l, err := Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	env := l.Upstreams()[0].StdioEnv
	if _, ok := env["SECRET_HOST_VAR"]; ok {
		t.Fatalf("secret env must not be inherited")
	}
}

func TestSessionTimeoutZeroWarning(t *testing.T) {
	l, err := Parse([]byte("version: 1\nserver:\n  session_timeout: 0s\nauth:\n  enabled: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range l.Warnings {
		if strings.Contains(w, "session_timeout") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected session_timeout warning, got %v", l.Warnings)
	}
}

func TestAllowRemoteLoopbackWarning(t *testing.T) {
	l, err := Parse([]byte("version: 1\nserver:\n  listen: \"127.0.0.1:8080\"\n  allow_remote: true\nauth:\n  enabled: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range l.Warnings {
		if strings.Contains(w, "allow_remote") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected allow_remote loopback warning, got %v", l.Warnings)
	}
}

func TestListenNonLoopbackRequiresGate(t *testing.T) {
	cfg := "version: 1\nserver:\n  listen: \"0.0.0.0:8080\"\n  allow_remote: true\nauth:\n  enabled: false\n"
	if _, err := Parse([]byte(cfg)); err == nil {
		t.Fatal("expected remote gate error")
	}
	cfg2 := "version: 1\nserver:\n  listen: \"0.0.0.0:8080\"\n  allowed_hosts: [\"127.0.0.1\"]\n  allow_remote: true\nauth:\n  enabled: true\n  tokens:\n    - name: t\n      profile: default\n      token_hash: \"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"\nprofiles:\n  default: {}\n"
	if _, err := Parse([]byte(cfg2)); err != nil {
		t.Fatalf("expected valid remote config: %v", err)
	}
}

func parseErrContains(t *testing.T, cfg, want string) {
	t.Helper()
	_, err := Parse([]byte(cfg))
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error containing %q, got %v", want, err)
	}
}

func TestProcessIdleTimeoutZeroAllowed(t *testing.T) {
	l, err := Parse([]byte("version: 1\nprocess:\n  idle_timeout: 0s\n"))
	if err != nil {
		t.Fatalf("idle_timeout 0 should be allowed: %v", err)
	}
	if l.Vals.IdleTimeoutProc != 0 {
		t.Fatalf("idle_timeout = %v, want 0", l.Vals.IdleTimeoutProc)
	}
	parseErrContains(t, "version: 1\nprocess:\n  idle_timeout: -1s\n", "process.idle_timeout")
}

func TestUpstreamTimeoutValidationAllTransports(t *testing.T) {
	cases := []struct {
		name string
		up   string
	}{
		{"http list_timeout", "  - name: a\n    transport: streamable_http\n    url: http://example.com/mcp\n    list_timeout: 0s\n"},
		{"http startup_timeout", "  - name: a\n    transport: streamable_http\n    url: http://example.com/mcp\n    startup_timeout: -1s\n"},
		{"sse list_timeout", "  - name: a\n    transport: sse\n    url: http://example.com/sse\n    list_timeout: -1s\n"},
		{"sse startup_timeout", "  - name: a\n    transport: sse\n    url: http://example.com/sse\n    startup_timeout: 0s\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parseErrContains(t, "version: 1\nupstreams:\n"+tc.up, "must be > 0")
		})
	}
	if _, err := Parse([]byte("version: 1\nupstreams:\n  - name: a\n    transport: streamable_http\n    url: http://example.com/mcp\n    list_timeout: 1s\n    startup_timeout: 2s\n")); err != nil {
		t.Fatalf("valid HTTP timeouts rejected: %v", err)
	}
}

func TestMCPPathRejectsUnreachableCharacters(t *testing.T) {
	for _, p := range []string{"/mcp?x=1", "/mcp#frag", "/mcp path", "/mcp%20x"} {
		parseErrContains(t, "version: 1\nserver:\n  mcp_path: "+strconvQuote(p)+"\n", "server.mcp_path")
	}
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func TestAllowedHostsAndOriginsValidation(t *testing.T) {
	for _, h := range []string{"*", "*.example.com", "", "bad host", "http://x"} {
		parseErrContains(t, "version: 1\nserver:\n  allowed_hosts: ["+strconvQuote(h)+"]\n", "server.allowed_hosts")
	}
	for _, o := range []string{"ftp://app.example.com", "https://user@example.com", "https://app.example.com/path", "null"} {
		parseErrContains(t, "version: 1\nserver:\n  allowed_origins: ["+strconvQuote(o)+"]\n", "server.allowed_origins")
	}
	good := "version: 1\nserver:\n  allowed_hosts: [\"hub.example.com\", \"127.0.0.1\", \"[::1]\"]\n  allowed_origins: [\"https://app.example.com\", \"http://localhost:3000\"]\nauth:\n  enabled: false\n"
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("valid hosts/origins rejected: %v", err)
	}
}

func TestConfigWarnings(t *testing.T) {
	hasWarning := func(l *Loaded, sub string) bool {
		for _, w := range l.Warnings {
			if strings.Contains(w, sub) {
				return true
			}
		}
		return false
	}
	// write_timeout > 0 may cut SSE streams
	l, err := Parse([]byte("version: 1\nserver:\n  write_timeout: 30s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(l, "write_timeout") {
		t.Fatalf("expected write_timeout warning, got %v", l.Warnings)
	}
	// auth disabled warning and ignored tokens message
	l, err = Parse([]byte("version: 1\nauth:\n  enabled: false\n  tokens:\n    - name: t\n      profile: default\n      token_hash: \"sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(l, "auth.enabled is false") || !hasWarning(l, "ignored") {
		t.Fatalf("expected auth-disabled warnings, got %v", l.Warnings)
	}
	// keep_alive makes explicit idle_timeout ineffective
	l, err = Parse([]byte("version: 1\nupstreams:\n  - name: a\n    transport: stdio\n    command: /bin/true\n    keep_alive: true\n    idle_timeout: 10m\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !hasWarning(l, "idle_timeout is ignored") {
		t.Fatalf("expected keep_alive warning, got %v", l.Warnings)
	}
}

func TestStdioCommandDirAppendedToChildPath(t *testing.T) {
	binDir := filepath.Join(t.TempDir(), "nodejs", "bin")
	cmd := filepath.Join(binDir, "npx")
	cfg := func(extra string) string {
		return "version: 1\n" + extra + "upstreams:\n  - name: a\n    transport: stdio\n    command: " + strconvQuote(cmd) + "\n"
	}

	l, err := Parse([]byte(cfg("process:\n  env_whitelist: []\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Upstreams()[0].StdioEnv["PATH"]; got != binDir {
		t.Fatalf("PATH=%q, want %q", got, binDir)
	}

	// Explicit PATH order is preserved; command dir is appended.
	sep := string(os.PathListSeparator)
	l, err = Parse([]byte(cfg("process:\n  env_whitelist: []\n")))
	if err != nil {
		t.Fatal(err)
	}
	_ = l
	explicit := "/usr/bin" + sep + "/bin"
	yaml := "version: 1\nprocess:\n  env_whitelist: []\nupstreams:\n  - name: a\n    transport: stdio\n    command: " + strconvQuote(cmd) + "\n    env:\n      PATH: " + strconvQuote(explicit) + "\n"
	l, err = Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := l.Upstreams()[0].StdioEnv["PATH"], explicit+sep+binDir; got != want {
		t.Fatalf("PATH=%q, want %q", got, want)
	}

	// Already-present command dir is not duplicated.
	already := binDir + sep + explicit
	yaml = strings.Replace(yaml, strconvQuote(explicit), strconvQuote(already), 1)
	l, err = Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Upstreams()[0].StdioEnv["PATH"]; got != already {
		t.Fatalf("PATH=%q, want %q", got, already)
	}

	// Bare command names are resolved via PATH; do not synthesize PATH.
	bare := "version: 1\nprocess:\n  env_whitelist: []\nupstreams:\n  - name: a\n    transport: stdio\n    command: npx\n"
	l, err = Parse([]byte(bare))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Upstreams()[0].StdioEnv["PATH"]; ok {
		t.Fatalf("bare command should not synthesize PATH: %v", l.Upstreams()[0].StdioEnv)
	}
}

func TestStdioCommandPathEdgeCases(t *testing.T) {
	// Symlinked command resolves to the real target's directory.
	realDir := filepath.Join(t.TempDir(), "real", "bin")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realCmd := filepath.Join(realDir, "npx")
	if err := os.WriteFile(realCmd, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	linkCmd := filepath.Join(linkDir, "npx")
	yaml := "version: 1\nprocess:\n  env_whitelist: []\nupstreams:\n  - name: a\n    transport: stdio\n    command: " + strconvQuote(linkCmd) + "\n"
	l, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	gotPath := l.Upstreams()[0].StdioEnv["PATH"]
	parts := filepath.SplitList(gotPath)
	hasReal, hasLink := false, false
	for _, p := range parts {
		if filepath.Clean(p) == realDir {
			hasReal = true
		}
		if filepath.Clean(p) == linkDir {
			hasLink = true
		}
	}
	if !hasReal || !hasLink {
		t.Fatalf("symlink PATH=%q, want both link dir %q and real dir %q", gotPath, linkDir, realDir)
	}

	// Explicit empty PATH is respected (no auto-injection).
	yaml = "version: 1\nprocess:\n  env_whitelist: []\nupstreams:\n  - name: a\n    transport: stdio\n    command: " + strconvQuote(realCmd) + "\n    env:\n      PATH: \"\"\n"
	l, err = Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := l.Upstreams()[0].StdioEnv["PATH"]; !ok || got != "" {
		t.Fatalf("explicit empty PATH not respected: %q (present=%v)", got, ok)
	}

	// Filesystem-root commands do not append "/" to PATH.
	yaml = "version: 1\nprocess:\n  env_whitelist: []\nupstreams:\n  - name: a\n    transport: stdio\n    command: \"/npx\"\n"
	l, err = Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Upstreams()[0].StdioEnv["PATH"]; ok {
		t.Fatalf("root command should not add PATH: %v", l.Upstreams()[0].StdioEnv)
	}
}

func TestWindowsEnvKeyCollapse(t *testing.T) {
	env := map[string]string{"Path": "host-path"}
	setEnvValueOS(env, "PATH", "explicit-path", true)
	if len(env) != 1 || env["Path"] != "explicit-path" {
		t.Fatalf("windows env keys not collapsed/overridden: %v", env)
	}
	env2 := map[string]string{"PATH": "a"}
	setEnvValueOS(env2, "Path", "b", true)
	if len(env2) != 1 || env2["PATH"] != "b" {
		t.Fatalf("windows env keys not collapsed: %v", env2)
	}
}
