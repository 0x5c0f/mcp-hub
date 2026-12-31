//go:build linux

package cli

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/server"
)

func systemdQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	s = strings.ReplaceAll(s, `$`, `$$`)
	return `"` + s + `"`
}

func runService(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printServiceHelp(stderr)
		return 2
	}
	switch args[0] {
	case "-h", "--help":
		printServiceHelp(stdout)
		return 0
	case "help":
		if len(args) > 1 {
			switch args[1] {
			case "install":
				printServiceInstallHelp(stdout)
			case "uninstall":
				printServiceUninstallHelp(stdout)
			default:
				fmt.Fprintf(stderr, "unknown service help topic: %s\n", args[1])
				return 2
			}
			return 0
		}
		printServiceHelp(stdout)
		return 0
	case "install":
		return serviceInstallSystemd(args[1:], stdout, stderr)
	case "uninstall":
		return serviceUninstallSystemd(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown service subcommand: %s\nrun 'mcp-hub help service' for details\n", args[0])
		return 2
	}
}

func serviceInstallSystemd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("service install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "mcp-hub", "服务名（<name>.service）")
	cfgPath := fs.String("config", "", "配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml）")
	listen := fs.String("listen", "", "传给服务的 --listen 监听覆盖（host:port）")
	user := fs.String("user", "", "以该用户/组运行服务（默认拒绝 root，推荐显式指定）")
	logFile := fs.String("log-file", "", "日志文件路径（传给 serve --log-file）")
	unitDir := fs.String("unit-dir", "/etc/systemd/system", "systemd unit 输出目录")
	dryRun := fs.Bool("dry-run", false, "仅打印 unit 文件，不写入系统")
	noStart := fs.Bool("no-start", false, "写入 unit 但不 enable/start")
	allowRoot := fs.Bool("allow-root", false, "允许未指定 --user 时以 root 运行")
	if done, code := parseFlags(fs, args, printServiceInstallHelp, stdout, stderr); done {
		return code
	}
	svcName := strings.TrimSuffix(*name, ".service")
	if !validServiceName(svcName) {
		fmt.Fprintln(stderr, "service install: invalid --name (allowed: letters, digits, _ . -; max 64; no ..)")
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "service install:", err)
		return 1
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	if hasControlChars(exe) {
		fmt.Fprintln(stderr, "service install: executable path contains control characters")
		return 2
	}
	cfg := resolveConfigPath(*cfgPath)
	absCfg, err := filepath.Abs(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "service install:", err)
		return 1
	}
	if _, err := os.Stat(absCfg); err != nil {
		fmt.Fprintf(stderr, "service install: config file %s: %v\n", absCfg, err)
		return 2
	}
	cleanUnitDir := filepath.Clean(*unitDir)
	underTmp := absCfg == "/tmp" || strings.HasPrefix(absCfg, "/tmp/") || strings.HasPrefix(absCfg, "/var/tmp/")
	if underTmp && cleanUnitDir == "/etc/systemd/system" {
		if !*dryRun {
			fmt.Fprintf(stderr, "service install: config path %s is under /tmp but the unit uses PrivateTmp=true; move the config to /etc/mcp-hub/ or another persistent path\n", absCfg)
			return 2
		}
		fmt.Fprintf(stderr, "warning: config path %s is under /tmp; the generated unit uses PrivateTmp=true and will not see it\n", absCfg)
	}
	if hasControlChars(absCfg) || hasControlChars(*listen) || hasControlChars(*logFile) {
		fmt.Fprintln(stderr, "service install: paths/listen/log-file must not contain control characters")
		return 2
	}
	if _, err := config.LoadFileWithOverrides(absCfg, config.Overrides{Listen: *listen}); err != nil {
		fmt.Fprintf(stderr, "service install: invalid configuration: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
		return 2
	}

	userName := strings.TrimSpace(*user)
	var homeDir, groupLine string
	if userName == "" {
		if !*allowRoot {
			if *dryRun {
				fmt.Fprintln(stderr, "warning: no --user specified; generated service would run as root (pass --user or --allow-root)")
			} else {
				fmt.Fprintln(stderr, "service install: refusing to install a root service; pass --user <user> (recommended) or --allow-root")
				return 2
			}
		}
		homeDir, _ = os.UserHomeDir()
	} else {
		if hasControlChars(userName) || !validServiceName(userName) {
			fmt.Fprintln(stderr, "service install: invalid --user")
			return 2
		}
		u, err := osuser.Lookup(userName)
		if err != nil {
			fmt.Fprintf(stderr, "service install: user %q not found: %v\n", userName, err)
			return 2
		}
		homeDir = u.HomeDir
		groupLine = u.Username
		if g, err := osuser.LookupGroupId(u.Gid); err == nil && g.Name != "" {
			groupLine = g.Name
		} else {
			groupLine = u.Gid
		}
		if homeDir == "" {
			fmt.Fprintf(stderr, "service install: cannot determine HOME for user %q\n", userName)
			return 2
		}
	}

	execStart := systemdQuote(exe) + " serve --config " + systemdQuote(absCfg)
	if *listen != "" {
		execStart += " --listen " + systemdQuote(*listen)
	}
	if *logFile != "" {
		absLog, _ := filepath.Abs(*logFile)
		execStart += " --log-file " + systemdQuote(absLog)
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=mcp-hub MCP aggregation gateway\n")
	b.WriteString("After=network-online.target\nWants=network-online.target\n\n")
	b.WriteString("[Service]\nType=simple\n")
	b.WriteString("ExecStart=" + execStart + "\n")
	b.WriteString("ExecReload=/bin/kill -HUP $MAINPID\n")
	b.WriteString("Restart=on-failure\nRestartSec=2s\nTimeoutStopSec=40s\n")
	if userName != "" {
		b.WriteString("User=" + userName + "\nGroup=" + groupLine + "\n")
	}
	if homeDir != "" && !hasControlChars(homeDir) {
		b.WriteString("Environment=HOME=" + systemdQuote(homeDir) + "\n")
	}
	b.WriteString("NoNewPrivileges=true\nPrivateTmp=true\nProtectSystem=full\n")
	b.WriteString("ProtectControlGroups=true\nProtectKernelTunables=true\nProtectKernelModules=true\n")
	b.WriteString("CapabilityBoundingSet=\nRestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX\n\n")
	b.WriteString("[Install]\nWantedBy=multi-user.target\n")
	unit := b.String()
	unitPath := filepath.Clean(filepath.Join(cleanUnitDir, svcName+".service"))
	if filepath.Dir(unitPath) != cleanUnitDir {
		fmt.Fprintln(stderr, "service install: invalid unit path")
		return 2
	}
	if *dryRun {
		fmt.Fprintf(stdout, "# would write %s\n%s", unitPath, unit)
		return 0
	}
	if err := os.MkdirAll(cleanUnitDir, 0o755); err != nil {
		fmt.Fprintln(stderr, "service install:", err)
		return 1
	}
	if err := os.WriteFile(unitPath, []byte(unit), 0o644); err != nil {
		fmt.Fprintln(stderr, "service install:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s\n", unitPath)
	if *noStart {
		fmt.Fprintf(stdout, "not starting service (--no-start). Enable manually: systemctl daemon-reload && systemctl enable --now %s.service\n", svcName)
		return 0
	}
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		fmt.Fprintf(stderr, "service install: systemctl not found; unit written to %s; enable it manually\n", unitPath)
		return 1
	}
	for _, cmdArgs := range [][]string{{"daemon-reload"}, {"enable", "--now", svcName + ".service"}} {
		cmd := exec.Command(systemctl, cmdArgs...)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(stderr, "service install: systemctl %s failed: %v\n", strings.Join(cmdArgs, " "), err)
			return 1
		}
	}
	fmt.Fprintf(stdout, "service %s installed and started; check: systemctl status %s.service\n", svcName, svcName)
	return 0
}

func serviceUninstallSystemd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("service uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "mcp-hub", "服务名（<name>.service）")
	unitDir := fs.String("unit-dir", "/etc/systemd/system", "systemd unit 目录")
	if done, code := parseFlags(fs, args, printServiceUninstallHelp, stdout, stderr); done {
		return code
	}
	svcName := strings.TrimSuffix(*name, ".service")
	if !validServiceName(svcName) {
		fmt.Fprintln(stderr, "service uninstall: invalid --name")
		return 2
	}
	cleanUnitDir := filepath.Clean(*unitDir)
	unitPath := filepath.Clean(filepath.Join(cleanUnitDir, svcName+".service"))
	if filepath.Dir(unitPath) != cleanUnitDir {
		fmt.Fprintln(stderr, "service uninstall: invalid unit path")
		return 2
	}
	if systemctl, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command(systemctl, "disable", "--now", svcName+".service").Run()
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "service uninstall:", err)
		return 1
	}
	if systemctl, err := exec.LookPath("systemctl"); err == nil {
		_ = exec.Command(systemctl, "daemon-reload").Run()
	}
	fmt.Fprintf(stdout, "service %s uninstalled (%s removed)\n", svcName, unitPath)
	return 0
}

// tryRunAsService is a no-op on Linux (systemd runs the binary directly).
func tryRunAsService(srv *server.Server, logger *slog.Logger, timeout time.Duration, serviceName string) (bool, int) {
	return false, 0
}
