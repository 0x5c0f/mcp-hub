package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCfg(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cfg.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckConfig(t *testing.T) {
	good := writeCfg(t, "version: 1\nauth:\n  enabled: false\n")
	var out, errOut bytes.Buffer
	if code := Run([]string{"check-config", "--config", good}, &out, &errOut); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errOut.String())
	}
	if strings.TrimSpace(out.String()) != "ok" {
		t.Fatalf("stdout=%q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", good, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("json exit=%d", code)
	}
	if !strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("json out=%q", out.String())
	}
	bad := writeCfg(t, "version: 1\nunknown: 1\n")
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", bad}, &out, &errOut); code != 2 {
		t.Fatalf("bad exit=%d", code)
	}
	if !strings.Contains(errOut.String(), "config error") {
		t.Fatalf("stderr=%q", errOut.String())
	}
	// missing file
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", filepath.Join(t.TempDir(), "missing.yaml")}, &out, &errOut); code != 2 {
		t.Fatalf("missing exit=%d", code)
	}
}

func TestTokenGenerateAndHash(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"token", "generate", "--name", "smoke", "--profile", "default"}, &out, &errOut); code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "token: mcphub_") || !strings.Contains(lines[1], "token_hash: \"sha256:") {
		t.Fatalf("output format unexpected:\n%s", out.String())
	}
	token := strings.TrimPrefix(lines[0], "token: ")
	hashLine := strings.TrimPrefix(lines[1], "token_hash: ")
	hashLine = strings.Trim(hashLine, "\"")
	// token hash subcommand
	oldStdin := os.Stdin
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = r
	_, _ = w.WriteString(token + "\n")
	w.Close()
	var hout, herr bytes.Buffer
	code := Run([]string{"token", "hash"}, &hout, &herr)
	os.Stdin = oldStdin
	if code != 0 {
		t.Fatalf("hash exit=%d stderr=%s", code, herr.String())
	}
	if strings.TrimSpace(hout.String()) != hashLine {
		t.Fatalf("hash mismatch: %q vs %q", hout.String(), hashLine)
	}
	// missing args
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"token", "generate"}, &out, &errOut); code != 2 {
		t.Fatalf("expected exit 2")
	}
}

func TestVersionAndUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatalf("version exit=%d", code)
	}
	if !strings.Contains(out.String(), "mcp-hub") {
		t.Fatalf("version out=%q", out.String())
	}
	if code := Run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown cmd exit=%d", code)
	}
	if code := Run(nil, &out, &errOut); code != 2 {
		t.Fatalf("no args exit=%d", code)
	}
}

func TestInitCommand(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "mcp-hub.yaml")
	var out, errOut bytes.Buffer
	if code := Run([]string{"init", "--output", outPath}, &out, &errOut); code != 0 {
		t.Fatalf("init exit=%d stderr=%s", code, errOut.String())
	}
	if st, err := os.Stat(outPath); err != nil || st.Size() == 0 {
		t.Fatalf("template not written: %v", err)
	}
	// generated template must pass check-config
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", outPath}, &out, &errOut); code != 0 {
		t.Fatalf("template check-config exit=%d stderr=%s", code, errOut.String())
	}
	// should refuse overwrite without --force
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"init", "--output", outPath}, &out, &errOut); code != 2 {
		t.Fatalf("expected exit 2 on existing file, got %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"init", "--output", outPath, "--force"}, &out, &errOut); code != 0 {
		t.Fatalf("force init exit=%d stderr=%s", code, errOut.String())
	}
}

func TestListenOverride(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(cfg, []byte("version: 1\nauth:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"check-config", "--config", cfg, "--listen", "127.0.0.1:19090"}, &out, &errOut); code != 0 {
		t.Fatalf("loopback listen override failed: %d %s", code, errOut.String())
	}
	// non-loopback override without remote/auth/token must be rejected
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", cfg, "--listen", "0.0.0.0:19090"}, &out, &errOut); code != 2 {
		t.Fatalf("expected remote gate failure, got %d", code)
	}
	// env MCP_HUB_LISTEN fallback (flag empty)
	t.Setenv("MCP_HUB_LISTEN", "0.0.0.0:19090")
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check-config", "--config", cfg}, &out, &errOut); code != 2 {
		t.Fatalf("expected env override remote gate failure, got %d", code)
	}
}

func TestServiceDryRun(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(cfg, []byte("version: 1\nauth:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Run([]string{"service", "install", "--dry-run", "--config", cfg, "--listen", "127.0.0.1:18080"}, &out, &errOut); code != 0 {
		t.Fatalf("dry-run exit=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "ExecStart=") || !strings.Contains(out.String(), "127.0.0.1:18080") {
		t.Fatalf("dry-run output unexpected:\n%s", out.String())
	}
	// write unit to temp unit-dir with --no-start, then uninstall
	unitDir := filepath.Join(dir, "units")
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "install", "--config", cfg, "--unit-dir", unitDir, "--no-start", "--allow-root", "--name", "mcp-hub-test"}, &out, &errOut); code != 0 {
		t.Fatalf("install unit exit=%d stderr=%s", code, errOut.String())
	}
	unit := filepath.Join(unitDir, "mcp-hub-test.service")
	if _, err := os.Stat(unit); err != nil {
		t.Fatalf("unit not written: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "uninstall", "--unit-dir", unitDir, "--name", "mcp-hub-test"}, &out, &errOut); code != 0 {
		t.Fatalf("uninstall exit=%d stderr=%s", code, errOut.String())
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Fatalf("unit still exists after uninstall")
	}
}

func TestHelpCommand(t *testing.T) {
	// top-level help exits 0 and documents commands
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}} {
		var out, errOut bytes.Buffer
		if code := Run(args, &out, &errOut); code != 0 {
			t.Fatalf("%v exit=%d", args, code)
		}
		txt := out.String()
		for _, want := range []string{"serve", "check-config", "init", "token", "service", "version", "help"} {
			if !strings.Contains(txt, want) {
				t.Errorf("top help missing %q", want)
			}
		}
	}
	// per-command help
	cases := [][]string{
		{"help", "serve"}, {"serve", "--help"},
		{"help", "check-config"}, {"check-config", "-h"},
		{"help", "init"}, {"init", "--help"},
		{"help", "token"}, {"token", "--help"},
		{"help", "token", "generate"}, {"token", "generate", "--help"}, {"token", "help", "generate"},
		{"help", "token", "hash"}, {"token", "hash", "--help"},
		{"help", "service"}, {"service", "--help"},
		{"help", "service", "install"}, {"service", "install", "--help"}, {"service", "help", "install"},
		{"help", "service", "uninstall"}, {"service", "uninstall", "--help"},
		{"version", "--help"},
	}
	for _, args := range cases {
		var out, errOut bytes.Buffer
		code := Run(args, &out, &errOut)
		if code != 0 {
			t.Errorf("%v exit=%d stderr=%s", args, code, errOut.String())
			continue
		}
		if strings.TrimSpace(out.String()) == "" {
			t.Errorf("%v produced no help output", args)
		}
	}
	// service install help mentions key flags
	var out, errOut bytes.Buffer
	Run([]string{"help", "service", "install"}, &out, &errOut)
	if !strings.Contains(out.String(), "--dry-run") || !strings.Contains(out.String(), "--config") {
		t.Fatalf("service install help missing flags: %s", out.String())
	}
}

func TestFlagErrorExits2(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"serve", "--no-such-flag"}, &out, &errOut); code != 2 {
		t.Fatalf("expected exit 2 for unknown flag, got %d", code)
	}
}

func TestServiceSecurityValidation(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg.yaml")
	if err := os.WriteFile(cfg, []byte("version: 1\nauth:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// path traversal / invalid names
	for _, name := range []string{"../../victim/keep", "", "bad/name", "a b"} {
		var out, errOut bytes.Buffer
		if code := Run([]string{"service", "uninstall", "--unit-dir", dir, "--name", name}, &out, &errOut); code != 2 {
			t.Errorf("uninstall name %q: expected exit 2, got %d", name, code)
		}
		var out2, errOut2 bytes.Buffer
		if code := Run([]string{"service", "install", "--dry-run", "--user", "root", "--config", cfg, "--name", name}, &out2, &errOut2); code != 2 {
			t.Errorf("install name %q: expected exit 2, got %d", name, code)
		}
	}
	// nonexistent user must fail
	var out, errOut bytes.Buffer
	if code := Run([]string{"service", "install", "--dry-run", "--config", cfg, "--user", "no_such_user_xyz"}, &out, &errOut); code != 2 {
		t.Fatalf("missing user expected exit 2, got %d (%s)", code, errOut.String())
	}
	// missing --user in real (non-dry-run) install must fail unless --allow-root
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "install", "--config", cfg, "--unit-dir", dir, "--no-start"}, &out, &errOut); code != 2 {
		t.Fatalf("root without allow-root expected exit 2, got %d", code)
	}
	// control characters in listen rejected
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "install", "--dry-run", "--user", "root", "--config", cfg, "--listen", "127.0.0.1:18080\nExecStartPre=/bin/sh"}, &out, &errOut); code != 2 {
		t.Fatalf("control chars listen expected exit 2, got %d", code)
	}
	// invalid config (remote listen without auth) rejected at install
	badCfg := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badCfg, []byte("version: 1\nauth:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "install", "--dry-run", "--user", "root", "--config", badCfg, "--listen", "0.0.0.0:18080"}, &out, &errOut); code != 2 {
		t.Fatalf("invalid config listen expected exit 2, got %d", code)
	}
	// dry-run with /tmp config prints warning but succeeds with explicit user
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"service", "install", "--dry-run", "--user", "root", "--config", cfg}, &out, &errOut); code != 0 {
		t.Fatalf("dry-run expected 0, got %d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "PrivateTmp") {
		t.Fatalf("expected /tmp warning in dry-run, got %q", errOut.String())
	}
}
