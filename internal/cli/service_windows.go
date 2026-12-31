//go:build windows

package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/server"
)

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
	}
	switch args[0] {
	case "install":
		return serviceInstallWindows(args[1:], stdout, stderr)
	case "uninstall":
		return serviceUninstallWindows(args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, "unknown service subcommand (use install|uninstall)")
		return 2
	}
}

func serviceInstallWindows(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("service install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "mcp-hub", "Windows 服务名")
	cfgPath := fs.String("config", "", "配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml）")
	listen := fs.String("listen", "", "传给服务的 --listen 监听覆盖（host:port）")
	logFile := fs.String("log-file", "", "日志文件（默认配置文件同目录 mcp-hub.log）")
	displayName := fs.String("display-name", "mcp-hub MCP Aggregation Gateway", "服务显示名称")
	dryRun := fs.Bool("dry-run", false, "仅打印将创建的服务配置，不安装")
	noStart := fs.Bool("no-start", false, "安装服务但不启动")
	if done, code := parseFlags(fs, args, printServiceInstallHelp, stdout, stderr); done {
		return code
	}
	if !validServiceName(*name) {
		fmt.Fprintln(stderr, "service install: invalid --name")
		return 2
	}
	if hasControlChars(*listen) || hasControlChars(*logFile) || hasControlChars(*displayName) {
		fmt.Fprintln(stderr, "service install: paths/names must not contain control characters")
		return 2
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "service install:", err)
		return 1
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
	if _, err := config.LoadFileWithOverrides(absCfg, config.Overrides{Listen: *listen}); err != nil {
		fmt.Fprintf(stderr, "service install: invalid configuration: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
		return 2
	}
	lf := *logFile
	if lf == "" {
		lf = filepath.Join(filepath.Dir(absCfg), "mcp-hub.log")
	}
	lf, _ = filepath.Abs(lf)
	svcArgs := []string{"serve", "--config", absCfg, "--log-file", lf, "--service-name", *name}
	if *listen != "" {
		svcArgs = append(svcArgs, "--listen", *listen)
	}
	if *dryRun {
		fmt.Fprintf(stdout, "# would create Windows service %q\n# binary: %s\n# args: %s\n", *name, exe, strings.Join(svcArgs, " "))
		return 0
	}
	m, err := mgr.Connect()
	if err != nil {
		fmt.Fprintf(stderr, "service install: connect SCM failed (run as Administrator): %v\n", err)
		return 1
	}
	defer m.Disconnect()
	s, err := m.CreateService(*name, exe, mgr.Config{
		DisplayName: *displayName,
		Description: "Self-hosted MCP aggregation gateway",
		StartType:   mgr.StartAutomatic,
	}, svcArgs...)
	if err != nil {
		fmt.Fprintf(stderr, "service install: CreateService failed: %v\n", err)
		return 1
	}
	defer s.Close()
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 2 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.NoAction},
	}, 86400); err != nil {
		fmt.Fprintf(stderr, "service install: warning: could not set recovery actions: %v\n", err)
	}
	fmt.Fprintf(stdout, "installed Windows service %q (log: %s)\n", *name, lf)
	if !*noStart {
		if err := s.Start(); err != nil {
			fmt.Fprintf(stderr, "service install: service created but failed to start: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "service %q started\n", *name)
	}
	return 0
}

func serviceUninstallWindows(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("service uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "mcp-hub", "Windows 服务名")
	dryRun := fs.Bool("dry-run", false, "仅打印操作，不修改 SCM")
	if done, code := parseFlags(fs, args, printServiceUninstallHelp, stdout, stderr); done {
		return code
	}
	if !validServiceName(*name) {
		fmt.Fprintln(stderr, "service uninstall: invalid --name")
		return 2
	}
	if *dryRun {
		fmt.Fprintf(stdout, "# would stop and delete Windows service %q\n", *name)
		return 0
	}
	m, err := mgr.Connect()
	if err != nil {
		fmt.Fprintf(stderr, "service uninstall: connect SCM failed (run as Administrator): %v\n", err)
		return 1
	}
	defer m.Disconnect()
	s, err := m.OpenService(*name)
	if err != nil {
		fmt.Fprintf(stderr, "service uninstall: open service %q: %v\n", *name, err)
		return 1
	}
	defer s.Close()
	if st, err := s.Control(svc.Stop); err == nil && st.State == svc.StopPending {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			status, err := s.Query()
			if err != nil || status.State == svc.Stopped {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	if err := s.Delete(); err != nil {
		fmt.Fprintf(stderr, "service uninstall: delete failed: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "service %q uninstalled\n", *name)
	return 0
}

type winService struct {
	srv     *server.Server
	logger  *slog.Logger
	timeout time.Duration
}

func (w *winService) Execute(args []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}
	if err := w.srv.Start(); err != nil {
		if w.logger != nil {
			w.logger.Error("service start failed", "error", err.Error())
		}
		return false, 1
	}
	if w.logger != nil {
		w.logger.Info("mcp-hub service started", "listen", w.srv.Addr())
	}
	go w.srv.Prewarm(context.Background())
	changes <- svc.Status{State: svc.Running, Accepts: accepted}
	for {
		select {
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				changes <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				ctx, cancel := context.WithTimeout(context.Background(), w.timeout)
				w.srv.Shutdown(ctx, w.timeout)
				cancel()
				changes <- svc.Status{State: svc.Stopped}
				return false, 0
			}
		}
	}
}

func tryRunAsService(srv *server.Server, logger *slog.Logger, timeout time.Duration, serviceName string) (bool, int) {
	ok, err := svc.IsWindowsService()
	if err != nil || !ok {
		return false, 0
	}
	if serviceName == "" {
		serviceName = "mcp-hub"
	}
	h := &winService{srv: srv, logger: logger, timeout: timeout}
	if err := svc.Run(serviceName, h); err != nil {
		if logger != nil {
			logger.Error("service run failed", "error", err.Error())
		}
		return true, 1
	}
	return true, 0
}
