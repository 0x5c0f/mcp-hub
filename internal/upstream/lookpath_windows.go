//go:build windows

package upstream

import (
	"os"
	"path/filepath"
	"strings"
)

func lookPathInEnv(cmd, pathVal string) string {
	if pathVal == "" {
		pathVal = os.Getenv("PATH")
	}
	exts := []string{".com", ".exe", ".bat", ".cmd"}
	if pe := os.Getenv("PATHEXT"); pe != "" {
		for _, e := range strings.Split(pe, ";") {
			e = strings.TrimSpace(strings.ToLower(e))
			if e != "" && !strings.HasPrefix(e, ".") {
				e = "." + e
			}
			if e != "" {
				exts = append(exts, e)
			}
		}
	}
	hasExt := filepath.Ext(cmd) != ""
	tryDir := func(dir string) string {
		base := cmd
		if dir != "" {
			base = filepath.Join(dir, cmd)
		}
		if hasExt {
			if st, err := os.Stat(base); err == nil && !st.IsDir() {
				return base
			}
		}
		for _, e := range exts {
			cand := base + e
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
		if !hasExt {
			if st, err := os.Stat(base); err == nil && !st.IsDir() {
				return base
			}
		}
		return ""
	}
	if strings.ContainsAny(cmd, `/\`) {
		return cmd
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if p := tryDir(dir); p != "" {
			return p
		}
	}
	return cmd
}
