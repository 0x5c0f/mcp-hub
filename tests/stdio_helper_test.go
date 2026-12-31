//go:build !windows

package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestHelperProcess is invoked as a subprocess by stdio upstream tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_STDIO_HELPER") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	if pf := os.Getenv("HELPER_PID_FILE"); pf != "" {
		_ = os.WriteFile(pf, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	if mode == "dirty" {
		_, _ = os.Stdout.WriteString("this is not json\n")
		os.Exit(3)
	}
	if mode == "ignore_sigterm" {
		signal.Ignore(syscall.SIGTERM)
	}
	if mode == "grandchild" {
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: false}
		if err := cmd.Start(); err == nil {
			if cf := os.Getenv("HELPER_CHILD_PID_FILE"); cf != "" {
				_ = os.WriteFile(cf, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
			}
		}
	}
	if mode == "slow" {
		time.Sleep(2 * time.Second)
	}
	if mode == "crash" {
		os.Exit(7)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := mcp.NewServer(&mcp.Implementation{Name: "mock-stdio", Version: "1.0.0"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
		Logger:       logger,
	})
	s.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "echo from stdio",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if mode == "sleepcall" {
			time.Sleep(5 * time.Second)
		}
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		msg, _ := args["msg"].(string)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "stdio:" + msg}}}, nil
	})
	if mode == "stderrflood" {
		go func() {
			for i := 0; i < 1000; i++ {
				fmt.Fprintln(os.Stderr, "log line with lots of content that should be bounded", i)
			}
		}()
	}
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
