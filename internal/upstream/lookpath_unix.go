//go:build !windows

package upstream

import (
	"os"
	"path/filepath"
)

func lookPathInEnv(cmd, pathVal string) string {
	if pathVal == "" {
		pathVal = os.Getenv("PATH")
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, cmd)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand
		}
	}
	return cmd
}
