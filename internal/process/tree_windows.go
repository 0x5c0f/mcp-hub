//go:build windows

// Package process manages stdio upstream child processes and their process trees.
package process

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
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

// ErrUnsupported is returned on platforms without process tree support.
var ErrUnsupported = errors.New("stdio upstream processes are not supported on this platform")

// Tree is a started process owned by a Windows Job Object.
type Tree struct {
	cmd    *exec.Cmd
	pid    int
	job    windows.Handle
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
}

func windowsCommand(path string, args []string, dir string, env []string) *exec.Cmd {
	ext := strings.ToLower(filepath.Ext(path))
	var cmd *exec.Cmd
	if ext == ".cmd" || ext == ".bat" {
		comspec := os.Getenv("ComSpec")
		if comspec == "" {
			comspec = "cmd.exe"
		}
		cmd = exec.Command(comspec, append([]string{"/d", "/s", "/c", path}, args...)...)
	} else {
		cmd = exec.Command(path, args...)
	}
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	return cmd
}

// Start starts the process inside a Job Object (children inherit the job).
func Start(spec Spec) (*Tree, error) {
	if spec.Path == "" {
		return nil, errors.New("empty command")
	}
	env := spec.Env
	if env == nil {
		env = []string{}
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
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	cmd := windowsCommand(spec.Path, spec.Args, spec.Dir, env)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	stdin, err := cmd.StdinPipe()
	if err != nil {
		windows.CloseHandle(job)
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		stdoutR.Close()
		stdoutW.Close()
		stderrR.Close()
		stderrW.Close()
		return nil, err
	}
	stdoutW.Close()
	stderrW.Close()

	procH, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, procH)
		windows.CloseHandle(procH)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		windows.CloseHandle(job)
		stdoutR.Close()
		stderrR.Close()
		return nil, err
	}

	if spec.Grace <= 0 {
		spec.Grace = 5 * time.Second
	}
	if spec.MaxStderrBytes <= 0 {
		spec.MaxStderrBytes = 64 * 1024
	}
	t := &Tree{
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		job:       job,
		stdin:     stdin,
		stdout:    stdoutR,
		stderr:    stderrR,
		grace:     spec.Grace,
		stderrBuf: newRingBuffer(spec.MaxStderrBytes),
		exited:    make(chan struct{}),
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
		if t.job != 0 {
			// Terminate while holding the lock so closeJob cannot recycle the handle.
			_ = windows.TerminateJobObject(t.job, 1)
		}
		t.mu.Unlock()
		close(t.exited)
	}()
	return t, nil
}

func (t *Tree) PID() int                { return t.pid }
func (t *Tree) PGID() int               { return t.pid }
func (t *Tree) Stdin() io.WriteCloser   { return t.stdin }
func (t *Tree) Stdout() *os.File        { return t.stdout }
func (t *Tree) Exited() <-chan struct{} { return t.exited }
func (t *Tree) WaitErr() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.waitErr
}
func (t *Tree) Done() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.done
}
func (t *Tree) StderrText() string { return t.stderrBuf.String() }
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

func (t *Tree) terminateJob() {
	t.mu.Lock()
	if t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 1)
	}
	t.mu.Unlock()
}

func (t *Tree) closeJob() {
	t.mu.Lock()
	job := t.job
	t.job = 0
	t.mu.Unlock()
	if job != 0 {
		_ = windows.CloseHandle(job)
	}
}

// Stop closes stdin, waits Grace, then terminates the whole Job Object.
func (t *Tree) Stop() {
	t.stopOnce.Do(func() {
		_ = t.stdin.Close()
		wait := func(d time.Duration) bool {
			select {
			case <-t.exited:
				return true
			case <-time.After(d):
				return false
			}
		}
		if !wait(t.grace) {
			t.terminateJob()
			if !wait(t.grace) {
				_ = t.cmd.Process.Kill()
				wait(t.grace)
			}
		}
		t.terminateJob()
		t.closeJob()
		_ = t.stdout.Close()
		_ = t.stderr.Close()
	})
}

// Kill force-terminates the whole Job Object and releases its handle.
func (t *Tree) Kill() {
	if t.cmd.Process != nil {
		_ = t.cmd.Process.Kill()
	}
	t.terminateJob()
	t.closeJob()
}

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
