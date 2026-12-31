package main

import (
	"os"

	"github.com/0x5c0f/mcp-hub/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
