// Package cli implements mcp-hub command line subcommands.
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/auth"
	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/0x5c0f/mcp-hub/internal/router"
	"github.com/0x5c0f/mcp-hub/internal/server"
	"github.com/0x5c0f/mcp-hub/internal/upstream"
)

// Version is overridden at build time via -ldflags.
var Version = "dev"

// Run executes a CLI invocation and returns the exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:], stdout, stderr)
	case "check-config":
		return runCheckConfig(args[1:], stdout, stderr)
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "service":
		return runService(args[1:], stdout, stderr)
	case "token":
		return runToken(args[1:], stdout, stderr)
	case "version":
		if len(args) > 1 {
			if wantsHelp(args[1:]) {
				printVersionHelp(stdout)
				return 0
			}
			fmt.Fprintf(stderr, "version: unexpected arguments: %s\n", strings.Join(args[1:], " "))
			return 2
		}
		fmt.Fprintf(stdout, "mcp-hub %s (go %s, %s/%s)\n", Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return 0
	case "help", "-h", "--help":
		return runHelpCommand(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command: %s\nrun 'mcp-hub help' for the command list\n", args[0])
		return 2
	}
}

func usage(w io.Writer) { printTopHelp(w) }

func resolveListen(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return os.Getenv("MCP_HUB_LISTEN")
}

func resolveConfigPath(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if v := os.Getenv("MCP_HUB_CONFIG"); v != "" {
		return v
	}
	return "./mcp-hub.yaml"
}

func runCheckConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml）")
	listenFlag := fs.String("listen", "", "用 host:port 覆盖 server.listen 后再校验")
	asJSON := fs.Bool("json", false, "以 JSON 输出校验结果")
	if done, code := parseFlags(fs, args, printCheckConfigHelp, stdout, stderr); done {
		return code
	}
	loaded, err := config.LoadFileWithOverrides(resolveConfigPath(*cfgPath), config.Overrides{Listen: resolveListen(*listenFlag)})
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	for _, w := range loaded.Warnings {
		fmt.Fprintf(stderr, "warning: %s\n", w)
	}
	if *asJSON {
		out := map[string]any{
			"ok":        true,
			"upstreams": len(loaded.Config.Upstreams),
			"profiles":  len(loaded.Profiles),
		}
		if len(loaded.Warnings) > 0 {
			out["warnings"] = loaded.Warnings
		}
		b, _ := json.Marshal(out)
		fmt.Fprintln(stdout, string(b))
	} else {
		fmt.Fprintln(stdout, "ok")
	}
	return 0
}

func runToken(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printTokenHelp(stderr)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		if len(args) > 2 && args[1] == "help" {
			args = args[1:]
		}
		if args[0] == "help" && len(args) > 1 {
			switch args[1] {
			case "generate":
				printTokenGenerateHelp(stdout)
			case "hash":
				printTokenHashHelp(stdout)
			default:
				fmt.Fprintf(stderr, "unknown token help topic: %s\n", args[1])
				return 2
			}
			return 0
		}
		printTokenHelp(stdout)
		return 0
	}
	switch args[0] {
	case "generate":
		fs := flag.NewFlagSet("token generate", flag.ContinueOnError)
		fs.SetOutput(stderr)
		name := fs.String("name", "", "Token 条目名称（配置 auth.tokens[].name）")
		profile := fs.String("profile", "", "绑定的 Profile 名称")
		if done, code := parseFlags(fs, args[1:], printTokenGenerateHelp, stdout, stderr); done {
			return code
		}
		if *name == "" || *profile == "" {
			fmt.Fprintln(stderr, "token generate requires --name and --profile")
			fmt.Fprintln(stderr, "run 'mcp-hub help token generate' for details")
			return 2
		}
		if !validName(*name) || !validName(*profile) {
			fmt.Fprintln(stderr, "invalid name: must match ^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$")
			return 2
		}
		token, hash, err := auth.GenerateToken()
		if err != nil {
			fmt.Fprintln(stderr, "failed to generate token:", err)
			return 1
		}
		fmt.Fprintf(stdout, "token: %s\ntoken_hash: \"sha256:%s\"\n", token, hash)
		return 0
	case "hash":
		fs := flag.NewFlagSet("token hash", flag.ContinueOnError)
		if done, code := parseFlags(fs, args[1:], printTokenHashHelp, stdout, stderr); done {
			return code
		}
		br := bufio.NewReader(os.Stdin)
		line, err := br.ReadString('\n')
		if err != nil && len(line) == 0 {
			fmt.Fprintln(stderr, "failed to read token from stdin:", err)
			return 2
		}
		token := strings.TrimRight(line, "\r\n")
		if token == "" {
			fmt.Fprintln(stderr, "empty token")
			return 2
		}
		fmt.Fprintf(stdout, "sha256:%s\n", auth.HashToken(token))
		return 0
	default:
		fmt.Fprintf(stderr, "unknown token subcommand: %s\nrun 'mcp-hub help token' for details\n", args[0])
		return 2
	}
}

func validName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return false
		}
		if i == 0 && (r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "配置文件路径（默认 MCP_HUB_CONFIG 或 ./mcp-hub.yaml）")
	listenFlag := fs.String("listen", "", "覆盖 server.listen（host:port；环境变量 MCP_HUB_LISTEN）")
	logLevel := fs.String("log-level", "", "覆盖日志级别: debug|info|warn|error")
	logFormat := fs.String("log-format", "", "覆盖日志格式: json|text")
	logFilePath := fs.String("log-file", "", "日志追加写入文件（Windows 服务常用）")
	serviceName := fs.String("service-name", "mcp-hub", "Windows 服务名（service install 自动传入）")
	if done, code := parseFlags(fs, args, printServeHelp, stdout, stderr); done {
		return code
	}
	path := resolveConfigPath(*cfgPath)
	listenOverride := resolveListen(*listenFlag)
	ov := config.Overrides{Listen: listenOverride}

	loaded, err := config.LoadFileWithOverrides(path, ov)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	if *logLevel == "" {
		*logLevel = os.Getenv("MCP_HUB_LOG_LEVEL")
	}
	if *logFormat == "" {
		*logFormat = os.Getenv("MCP_HUB_LOG_FORMAT")
	}
	if *logLevel != "" {
		loaded.Vals.LogLevel = *logLevel
	}
	if *logFormat != "" {
		loaded.Vals.LogFormat = *logFormat
	}
	var logWriter io.Writer = stderr
	var logFileHandle *os.File
	if *logFilePath != "" {
		f, err := os.OpenFile(*logFilePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
		if err != nil {
			fmt.Fprintf(stderr, "serve: open log file: %v\n", err)
			return 1
		}
		_ = f.Chmod(0o640)
		logFileHandle = f
		logWriter = f
		defer logFileHandle.Close()
	}
	observability.SetOutput(logWriter)
	observability.SetLevel(loaded.Vals.LogLevel)
	logger := observability.NewLoggerTo(logWriter, loaded.Vals.LogLevel, loaded.Vals.LogFormat, loaded.Vals.MaxLogFieldBytes)
	for _, w := range loaded.Warnings {
		logger.Warn("config warning", "warning", w)
	}

	metrics := observability.NewMetrics()
	store := registry.NewStore()
	mgr := upstream.NewManager(logger, metrics, store, Version)
	rt := router.NewRouter(mgr, logger, metrics)
	srv := server.New(loaded, mgr, rt, logger, metrics, Version)

	timeout := loaded.Vals.ShutdownTimeout
	if handled, code := tryRunAsService(srv, logger, timeout, *serviceName); handled {
		return code
	}

	if err := srv.Start(); err != nil {
		logger.Error("failed to start server", "error", err.Error())
		return 1
	}
	logger.Info("mcp-hub started",
		"version", Version,
		"listen", srv.Addr(),
		"mcp_path", loaded.Vals.MCPPath,
		"auth_enabled", loaded.Vals.AuthEnabled,
	)
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv.Prewarm(baseCtx)

	sigCh := make(chan os.Signal, 4)
	setupSignals(sigCh)
	defer teardownSignals(sigCh)

	for {
		sig := <-sigCh
		if isReloadSignal(sig) {
			newLoaded, err := config.LoadFileWithOverrides(path, ov)
			if err != nil {
				metrics.ConfigReloadTotal.WithLabelValues("error").Inc()
				logger.Error("config reload failed; keeping previous configuration", "error", strings.ReplaceAll(err.Error(), "\n", "; "))
				continue
			}
			if *logLevel != "" {
				newLoaded.Vals.LogLevel = *logLevel
			}
			if *logFormat != "" {
				newLoaded.Vals.LogFormat = *logFormat
			}
			observability.SetLevel(newLoaded.Vals.LogLevel)
			for _, w := range newLoaded.Warnings {
				logger.Warn("config warning", "warning", w)
			}
			srv.Reload(newLoaded)
			metrics.ConfigReloadTotal.WithLabelValues("ok").Inc()
			logger.Info("config reloaded")
			continue
		}
		if isStopSignal(sig) {
			timeout := srv.CurrentVals().ShutdownTimeout
			if timeout <= 0 {
				timeout = loaded.Vals.ShutdownTimeout
			}
			logger.Info("shutting down", "timeout", timeout.String())
			// second signal forces immediate exit
			go func() {
				<-sigCh
				os.Exit(1)
			}()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			srv.Shutdown(ctx, timeout)
			cancel()
			logger.Info("shutdown complete")
			return 0
		}
	}
}

var _ = time.Second
