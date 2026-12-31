//go:build !windows

package tests

import (
	"github.com/0x5c0f/mcp-hub/internal/config"
)

func parseReload(y string) (*config.Loaded, error) {
	return config.Parse([]byte(y))
}
