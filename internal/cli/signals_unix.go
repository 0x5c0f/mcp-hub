//go:build !windows

package cli

import (
	"os"
	"os/signal"
	"syscall"
)

func setupSignals(ch chan os.Signal) {
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
}

func teardownSignals(ch chan os.Signal) { signal.Stop(ch) }

func isReloadSignal(sig os.Signal) bool { return sig == syscall.SIGHUP }

func isStopSignal(sig os.Signal) bool {
	return sig == syscall.SIGTERM || sig == syscall.SIGINT
}
