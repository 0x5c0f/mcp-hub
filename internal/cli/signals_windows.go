//go:build windows

package cli

import (
	"os"
	"os/signal"
)

func setupSignals(ch chan os.Signal) {
	signal.Notify(ch, os.Interrupt)
}

func teardownSignals(ch chan os.Signal) { signal.Stop(ch) }

func isReloadSignal(os.Signal) bool { return false }

func isStopSignal(sig os.Signal) bool { return sig == os.Interrupt }
