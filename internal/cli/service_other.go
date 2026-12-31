//go:build !linux && !windows

package cli

import (
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/0x5c0f/mcp-hub/internal/server"
)

func runService(args []string, stdout, stderr io.Writer) int {
	if wantsHelp(args) {
		printServiceHelp(stdout)
		return 0
	}
	fmt.Fprintln(stderr, "service install/uninstall is only supported on Linux (systemd) and Windows")
	return 2
}

func tryRunAsService(srv *server.Server, logger *slog.Logger, timeout time.Duration, serviceName string) (bool, int) {
	return false, 0
}
