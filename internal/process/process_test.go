//go:build unix

package process

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTreeStopKillsGroupIncludingGrandchildAndIgnoresSIGTERM(t *testing.T) {
	dir := t.TempDir()
	childPidFile := filepath.Join(dir, "child.pid")
	script := `trap "" TERM; sleep 300 & echo $! > ` + childPidFile + `; wait`
	tree, err := Start(Spec{
		Path:  "/bin/sh",
		Args:  []string{"-c", script},
		Env:   []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")},
		Grace: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := tree.PID()
	// wait for child pid file
	var childPid int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(childPidFile)
		if err == nil && len(b) > 0 {
			childPid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if childPid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if childPid == 0 {
		t.Fatal("grandchild pid not written")
	}
	start := time.Now()
	tree.Stop()
	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("stop elapsed=%v (expected grace then SIGKILL)", elapsed)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("leader pid %d still alive", pid)
	}
	if err := syscall.Kill(childPid, 0); err == nil {
		t.Fatalf("grandchild pid %d still alive", childPid)
	}
	// idempotent Stop
	tree.Stop()
}

func TestTreeStartNonexistentCommand(t *testing.T) {
	if _, err := Start(Spec{Path: filepath.Join(t.TempDir(), "nope"), Grace: time.Second}); err == nil {
		t.Fatal("expected error")
	}
}

func TestTreeNaturalExit(t *testing.T) {
	tree, err := Start(Spec{Path: "/bin/true", Grace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-tree.Exited():
	case <-time.After(3 * time.Second):
		t.Fatal("process did not exit")
	}
	tree.Stop()
	_ = exec.Command
}

func TestTreeEmptyEnvDoesNotInherit(t *testing.T) {
	t.Setenv("SECRET_HOST_TOKEN_XYZ", "leakme")
	tree, err := Start(Spec{Path: "/usr/bin/env", Env: []string{}, Grace: time.Second})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	b, _ := io.ReadAll(tree.Stdout())
	tree.Stop()
	if strings.Contains(string(b), "SECRET_HOST_TOKEN_XYZ") || strings.Contains(string(b), "leakme") {
		t.Fatalf("child inherited host env: %s", string(b))
	}
}
