//go:build unix

// Package process manages stdio upstream child processes and their process groups.
package process

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Spec describes how to start a child process.
type Spec struct {
	Path           string
	Args           []string
	Dir            string
	Env            []string
	Grace          time.Duration
	MaxStderrBytes int
}

// ErrUnsupported is returned on platforms without process group support.
var ErrUnsupported = errors.New("stdio upstream processes are not supported on this platform")

// Tree is a started process with its own process group.
type Tree struct {
	cmd    *exec.Cmd
	pid    int
	pgid   int
	stdin  io.WriteCloser
	stdout *os.File
	stderr *os.File

	grace     time.Duration
	stderrBuf *ringBuffer

	exited  chan struct{}
	waitErr error
	done    bool
	mu      sync.Mutex

	stopOnce sync.Once
	stopDone chan struct{}
}

// Start starts the process in its own process group.
func Start(spec Spec) (*Tree, error) {
	if spec.Path == "" {
		return nil, errors.New("empty command")
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		return nil, err
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.Dir
	env := spec.Env
	if env == nil {
		env = []string{}
	}
	cmd.Env = env
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	// Parent must close its copies of the write ends so EOF arrives on child exit.
	stdoutW.Close()
	stderrW.Close()

	if spec.Grace <= 0 {
		spec.Grace = 5 * time.Second
	}
	if spec.MaxStderrBytes <= 0 {
		spec.MaxStderrBytes = 64 * 1024
	}
	t := &Tree{
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		pgid:      cmd.Process.Pid,
		stdin:     stdin,
		stdout:    stdoutR,
		stderr:    stderrR,
		grace:     spec.Grace,
		stderrBuf: newRingBuffer(spec.MaxStderrBytes),
		exited:    make(chan struct{}),
		stopDone:  make(chan struct{}),
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stderrR.Read(buf)
			if n > 0 {
				t.stderrBuf.Write(buf[:n])
			}
			if err != nil {
				break
			}
		}
		stderrR.Close()
	}()
	go func() {
		err := cmd.Wait()
		t.mu.Lock()
		t.waitErr = err
		t.done = true
		t.mu.Unlock()
		// Clean up any grandchildren left in the process group.
		if syscall.Kill(-t.pgid, 0) == nil {
			_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
		}
		close(t.exited)
	}()
	return t, nil
}

// PID returns the process ID.
func (t *Tree) PID() int { return t.pid }

// PGID returns the process group ID.
func (t *Tree) PGID() int { return t.pgid }

// Stdin returns the write side of the child's stdin.
func (t *Tree) Stdin() io.WriteCloser { return t.stdin }

// Stdout returns the read side of the child's stdout.
func (t *Tree) Stdout() *os.File { return t.stdout }

// Exited returns a channel closed when the process has been reaped.
func (t *Tree) Exited() <-chan struct{} { return t.exited }

// WaitErr returns the exit error after Exited is closed.
func (t *Tree) WaitErr() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waitErr
}

// ExitedCleanly reports whether the process has exited.
func (t *Tree) Done() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.done
}

// StderrText returns the last bytes captured from stderr (bounded).
func (t *Tree) StderrText() string { return t.stderrBuf.String() }

// StderrLastLine returns the last non-empty line of captured stderr, truncated.
func (t *Tree) StderrLastLine(max int) string {
	s := t.StderrText()
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l != "" {
			if max > 0 && len(l) > max {
				l = l[:max]
			}
			return l
		}
	}
	return ""
}

// Stop gracefully terminates the whole process group. It is idempotent and
// waits for completion.
func (t *Tree) Stop() {
	t.stopOnce.Do(func() {
		go func() {
			defer close(t.stopDone)
			_ = t.stdin.Close()
			wait := func(d time.Duration) bool {
				select {
				case <-t.exited:
					return true
				case <-time.After(d):
					return false
				}
			}
			if wait(t.grace) {
				_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
				t.waitGroupGone(t.grace)
				t.closePipes()
				return
			}
			_ = syscall.Kill(-t.pgid, syscall.SIGTERM)
			if wait(t.grace) {
				_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
				t.waitGroupGone(t.grace)
				t.closePipes()
				return
			}
			_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
			if !wait(t.grace) {
				// Last resort: kill leader directly.
				if t.cmd.Process != nil {
					_ = t.cmd.Process.Kill()
				}
				wait(t.grace)
			}
			t.waitGroupGone(t.grace)
			t.closePipes()
		}()
		<-t.stopDone
	})
}

// waitGroupGone waits up to d for all processes in the group to disappear.
func (t *Tree) waitGroupGone(d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-t.pgid, 0); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Kill force-kills the whole process group.
func (t *Tree) Kill() {
	_ = syscall.Kill(-t.pgid, syscall.SIGKILL)
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
}

func (t *Tree) closePipes() {
	_ = t.stdout.Close()
	_ = t.stderr.Close()
}

// ringBuffer keeps the last max bytes written to it.
type ringBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newRingBuffer(max int) *ringBuffer { return &ringBuffer{max: max} }

func (r *ringBuffer) Write(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) >= r.max {
		r.buf = append(r.buf[:0], p[len(p)-r.max:]...)
		return
	}
	r.buf = append(r.buf, p...)
	if len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
}

func (r *ringBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.buf)
}

var _ = fmt.Sprintf
