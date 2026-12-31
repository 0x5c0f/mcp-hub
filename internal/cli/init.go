package cli

import (
	_ "embed"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

//go:embed templates/default-config.yaml
var defaultConfigTemplate []byte

func runInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	output := fs.String("output", "./mcp-hub.yaml", "输出配置文件路径")
	fs.StringVar(output, "o", "./mcp-hub.yaml", "输出配置文件路径（--output 简写）")
	force := fs.Bool("force", false, "目标已存在时覆盖")
	if done, code := parseFlags(fs, args, printInitHelp, stdout, stderr); done {
		return code
	}
	path := *output
	if path == "" {
		fmt.Fprintln(stderr, "init: empty output path")
		return 2
	}
	if st, err := os.Lstat(path); err == nil {
		if !*force {
			fmt.Fprintf(stderr, "init: %s already exists (use --force to overwrite)\n", path)
			return 2
		}
		if !st.Mode().IsRegular() {
			fmt.Fprintf(stderr, "init: %s exists and is not a regular file; refusing to overwrite\n", path)
			return 2
		}
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(stderr, "init:", err)
			return 1
		}
	}
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if !*force {
		flags = os.O_CREATE | os.O_EXCL | os.O_WRONLY
	}
	f, err := os.OpenFile(path, flags, 0o640)
	if err != nil {
		if os.IsExist(err) {
			fmt.Fprintf(stderr, "init: %s already exists (use --force to overwrite)\n", path)
			return 2
		}
		fmt.Fprintln(stderr, "init:", err)
		return 1
	}
	if _, err := f.Write(defaultConfigTemplate); err != nil {
		f.Close()
		fmt.Fprintln(stderr, "init:", err)
		return 1
	}
	_ = f.Chmod(0o640)
	if err := f.Close(); err != nil {
		fmt.Fprintln(stderr, "init:", err)
		return 1
	}
	abs, _ := filepath.Abs(path)
	fmt.Fprintf(stdout, "wrote default configuration template: %s\n", abs)
	fmt.Fprintf(stdout, "next:\n  mcp-hub check-config --config %s\n  mcp-hub serve --config %s\n", abs, abs)
	return 0
}
