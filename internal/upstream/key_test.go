package upstream

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/registry"
)

func testValues() config.Values {
	return config.Values{
		MaxRedirects:          5,
		DialTimeout:           10 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		MaxConnectionsPerHost: 20,
		MaxIdleConnections:    100,
		IdleConnectionTimeout: 90 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ShutdownGracePeriod:   5 * time.Second,
		MaxStderrBytes:        65536,
		ListTTL:               5 * time.Minute,
		MaxSchemaBytes:        262144,
		MaxDescriptionBytes:   8192,
		IdleTimeoutProc:       10 * time.Minute,
		StartupTimeout:        30 * time.Second,
		MaxToolsPerUpstream:   1000,
	}
}

func testStdioEff() config.EffectiveUpstream {
	return config.EffectiveUpstream{
		Config: &config.UpstreamConfig{
			Name:      "a",
			Transport: "stdio",
			Command:   "/bin/true",
		},
		Enabled:        true,
		Isolation:      "shared",
		StartupTimeout: 30 * time.Second,
		ListTimeout:    30 * time.Second,
		IdleTimeout:    10 * time.Minute,
		MaxTools:       1000,
	}
}

func testHTTPEff() config.EffectiveUpstream {
	return config.EffectiveUpstream{
		Config: &config.UpstreamConfig{
			Name:      "a",
			Transport: "streamable_http",
			URL:       "https://example.com/mcp",
		},
		Enabled:        true,
		Isolation:      "shared",
		StartupTimeout: 30 * time.Second,
		ListTimeout:    30 * time.Second,
		MaxTools:       1000,
	}
}

func TestComputeInstanceKeyStabilityAndScope(t *testing.T) {
	vals := testValues()
	std := testStdioEff()
	k1 := computeInstanceKey(std, "shared", vals)
	k2 := computeInstanceKey(std, "shared", vals)
	if k1 != k2 || len(k1) != 64 {
		t.Fatalf("unstable key: %q vs %q", k1, k2)
	}
	if kp := computeInstanceKey(std, "profile:p1", vals); kp == k1 {
		t.Fatal("scope must affect instance key")
	}
}

func TestSecurityPolicyInHTTPKeyOnly(t *testing.T) {
	vals := testValues()
	http := testHTTPEff()
	std := testStdioEff()
	baseHTTP := computeInstanceKey(http, "shared", vals)
	baseStd := computeInstanceKey(std, "shared", vals)

	changed := vals
	changed.MaxRedirects = 0
	if k := computeInstanceKey(http, "shared", changed); k == baseHTTP {
		t.Fatal("security policy change must change HTTP instance key")
	}
	if k := computeInstanceKey(std, "shared", changed); k != baseStd {
		t.Fatal("security policy must not change stdio instance key")
	}

	vals2 := vals
	vals2.ShutdownGracePeriod = time.Second
	vals2.MaxStderrBytes = 1024
	if k := computeInstanceKey(std, "shared", vals2); k == baseStd {
		t.Fatal("process grace/stderr change must change stdio instance key")
	}
	if k := computeInstanceKey(http, "shared", vals2); k != baseHTTP {
		t.Fatal("process grace/stderr must not change HTTP instance key")
	}
}

func TestInstancePolicyKey(t *testing.T) {
	a := testStdioEff()
	b := a
	b.ListTimeout = time.Minute
	if instancePolicyKey(a) == instancePolicyKey(b) {
		t.Fatal("list_timeout must affect instance policy key")
	}
	c := a
	c.Config = &config.UpstreamConfig{Name: "a", Transport: "stdio", Command: "/bin/true"}
	c.CallTimeout = time.Minute // entry-level, applied by Manager.CallTool
	if instancePolicyKey(a) != instancePolicyKey(c) {
		t.Fatal("entry-level call_timeout must not affect instance policy key")
	}
	d := derivePolicyInstanceKey("base", "p1")
	e := derivePolicyInstanceKey("base", "p2")
	if d == e || d == "base" || len(d) != 64 {
		t.Fatalf("derived keys invalid: %q %q", d, e)
	}
}

func TestSharedInstancesWithDifferentPoliciesDoNotOverwrite(t *testing.T) {
	cfg := "version: 1\nauth:\n  enabled: false\nupstreams:\n  - name: a\n    transport: stdio\n    command: /bin/true\n    max_concurrency: 1\n  - name: b\n    transport: stdio\n    command: /bin/true\n    max_concurrency: 2\n"
	loaded, err := config.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(nil, nil, registry.NewStore(), "test")
	m.Reconcile(loaded)
	ia := m.entries["a"].Instances["shared"]
	ib := m.entries["b"].Instances["shared"]
	if ia == nil || ib == nil {
		t.Fatal("missing instances")
	}
	if ia == ib {
		t.Fatal("entries with different instance policies must not share one instance")
	}
	if ia.spec.MaxConcurrency != 1 || ib.spec.MaxConcurrency != 2 {
		t.Fatalf("policy overwritten: a=%d b=%d", ia.spec.MaxConcurrency, ib.spec.MaxConcurrency)
	}
	// Same policies should still share one instance.
	cfgSame := "version: 1\nauth:\n  enabled: false\nupstreams:\n  - name: a\n    transport: stdio\n    command: /bin/true\n    max_concurrency: 2\n  - name: b\n    transport: stdio\n    command: /bin/true\n    max_concurrency: 2\n"
	loaded2, err := config.Parse([]byte(cfgSame))
	if err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(nil, nil, registry.NewStore(), "test")
	m2.Reconcile(loaded2)
	if m2.entries["a"].Instances["shared"] != m2.entries["b"].Instances["shared"] {
		t.Fatal("identical launch config and policies should share an instance")
	}
	m.StopAll(time.Second)
	m2.StopAll(time.Second)
}

func TestReloadSecurityAndProcessPolicyRebuildsInstances(t *testing.T) {
	httpCfg := func(mr int) string {
		return "version: 1\nauth:\n  enabled: false\nsecurity:\n  ssrf:\n    max_redirects: " + strconv.Itoa(mr) + "\nupstreams:\n  - name: up\n    transport: streamable_http\n    url: https://example.com/mcp\n"
	}
	l1, err := config.Parse([]byte(httpCfg(5)))
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(nil, nil, registry.NewStore(), "test")
	m.Reconcile(l1)
	inst1 := m.entries["up"].Instances["shared"]
	l2, err := config.Parse([]byte(httpCfg(2)))
	if err != nil {
		t.Fatal(err)
	}
	m.Reconcile(l2)
	inst2 := m.entries["up"].Instances["shared"]
	if inst1 == nil || inst2 == nil || inst1 == inst2 {
		t.Fatal("security policy change must rebuild HTTP instance")
	}

	stdioCfg := func(grace string) string {
		return "version: 1\nauth:\n  enabled: false\nprocess:\n  shutdown_grace_period: " + grace + "\nupstreams:\n  - name: up\n    transport: stdio\n    command: /bin/true\n"
	}
	ls1, err := config.Parse([]byte(stdioCfg("5s")))
	if err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(nil, nil, registry.NewStore(), "test")
	m2.Reconcile(ls1)
	s1 := m2.entries["up"].Instances["shared"]
	ls2, err := config.Parse([]byte(stdioCfg("1s")))
	if err != nil {
		t.Fatal(err)
	}
	m2.Reconcile(ls2)
	s2 := m2.entries["up"].Instances["shared"]
	if s1 == nil || s2 == nil || s1 == s2 {
		t.Fatal("process grace change must rebuild stdio instance")
	}
	m.StopAll(time.Second)
	m2.StopAll(time.Second)
}

func TestResolveCommandResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	realCmd := dir + string(os.PathSeparator) + "npx"
	if err := os.WriteFile(realCmd, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := t.TempDir() + string(os.PathSeparator) + "npx"
	if err := os.Symlink(realCmd, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got := resolveCommand(link, map[string]string{}); got != realCmd {
		t.Fatalf("resolveCommand(symlink)=%q, want %q", got, realCmd)
	}
}
