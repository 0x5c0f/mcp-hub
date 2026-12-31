package transport

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/observability"
	"github.com/0x5c0f/mcp-hub/internal/process"
)

const defaultMaxFrameBytes = 16 << 20

// ErrProtocol marks a protocol framing/decoding violation.
var ErrProtocol = errors.New("upstream protocol error")

// StdioTransport is a process-group aware mcp.Transport over stdin/stdout.
type StdioTransport struct {
	Path           string
	Args           []string
	Dir            string
	Env            []string
	Grace          time.Duration
	MaxStderrBytes int
	MaxFrameBytes  int
	Logger         *slog.Logger
	Upstream       string

	mu   sync.Mutex
	last *stdioConn
}

// Abort force-kills the child process group (used when startup times out).
func (t *StdioTransport) Abort() {
	t.mu.Lock()
	c := t.last
	t.mu.Unlock()
	if c != nil {
		c.tree.Kill()
	}
}

func (t *StdioTransport) maxFrame() int {
	if t.MaxFrameBytes > 0 {
		return t.MaxFrameBytes
	}
	return defaultMaxFrameBytes
}

// Connect starts the child process and returns an mcp.Connection.
func (t *StdioTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tree, err := process.Start(process.Spec{
		Path:           t.Path,
		Args:           t.Args,
		Dir:            t.Dir,
		Env:            t.Env,
		Grace:          t.Grace,
		MaxStderrBytes: t.MaxStderrBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("start upstream process: %w", err)
	}
	c := &stdioConn{
		tr:       t,
		tree:     tree,
		msgCh:    make(chan jsonrpc.Message, 64),
		done:     make(chan struct{}),
		closedCh: make(chan struct{}),
	}
	t.mu.Lock()
	t.last = c
	t.mu.Unlock()
	if t.Logger != nil {
		t.Logger.Debug("stdio process started", "upstream", t.Upstream, "pid", tree.PID())
	}
	go c.readLoop()
	go func() {
		<-tree.Exited()
		err := exitErr(tree.WaitErr())
		// Ensure Read unblocks after process exit.
		if t.Logger != nil {
			t.Logger.Debug("stdio process exited", "upstream", t.Upstream, "pid", tree.PID(), "error", observability.SanitizeError(err.Error()))
		}
		c.finish(fmt.Errorf("upstream process exited: %w", err))
	}()
	return c, nil
}

func exitErr(err error) error {
	if err == nil {
		return errors.New("exit status 0")
	}
	return err
}

type stdioConn struct {
	tr   *StdioTransport
	tree *process.Tree

	msgCh    chan jsonrpc.Message
	done     chan struct{}
	closedCh chan struct{}

	writeMu sync.Mutex

	errMu sync.Mutex
	err   error

	closeOnce  sync.Once
	finishOnce sync.Once
}

func (c *stdioConn) setErr(err error) {
	c.errMu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.errMu.Unlock()
}

func (c *stdioConn) getErr() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	if c.err != nil {
		return c.err
	}
	return io.EOF
}

func (c *stdioConn) finish(err error) {
	c.finishOnce.Do(func() {
		c.setErr(err)
		close(c.done)
	})
}

func (c *stdioConn) readLoop() {
	defer c.finish(nil)
	br := bufio.NewReaderSize(c.tree.Stdout(), 64*1024)
	max := c.tr.maxFrame()
	for {
		line, err := readFrame(br, max)
		if err != nil {
			if errors.Is(err, io.EOF) {
				if c.tree.Done() {
					c.finish(fmt.Errorf("upstream closed stdout: %v", exitErr(c.tree.WaitErr())))
				} else {
					c.finish(fmt.Errorf("upstream closed stdout: %w", err))
				}
				return
			}
			c.setErr(fmt.Errorf("%w: %v", ErrProtocol, err))
			if c.tr.Logger != nil {
				c.tr.Logger.Warn("upstream stdio protocol error", "upstream", c.tr.Upstream, "error", observability.SanitizeError(err.Error()))
			}
			go c.tree.Stop()
			return
		}
		msg, err := jsonrpc.DecodeMessage(line)
		if err != nil {
			c.setErr(fmt.Errorf("%w: invalid JSON-RPC frame: %v", ErrProtocol, err))
			if c.tr.Logger != nil {
				c.tr.Logger.Warn("upstream stdio protocol error", "upstream", c.tr.Upstream, "error", "invalid JSON-RPC frame")
			}
			go c.tree.Stop()
			return
		}
		select {
		case c.msgCh <- msg:
		case <-c.closedCh:
			return
		}
	}
}

// readFrame reads one newline-delimited frame up to max bytes. Empty lines and
// oversized or unterminated frames are protocol errors.
func readFrame(br *bufio.Reader, max int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > max {
			return nil, fmt.Errorf("frame exceeds %d bytes", max)
		}
		if err == bufio.ErrBufferFull {
			buf = append(buf, frag...)
			continue
		}
		if err != nil {
			if len(frag) > 0 || len(buf) > 0 {
				buf = append(buf, frag...)
				if errors.Is(err, io.EOF) {
					return nil, fmt.Errorf("unterminated frame at EOF")
				}
				return nil, err
			}
			return nil, err
		}
		buf = append(buf, frag...)
		break
	}
	// strip trailing \n and optional \r
	buf = buf[:len(buf)-1]
	if len(buf) > 0 && buf[len(buf)-1] == '\r' {
		buf = buf[:len(buf)-1]
	}
	if len(buf) == 0 {
		return nil, errors.New("empty frame on stdout")
	}
	return buf, nil
}

func (c *stdioConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	select {
	case m := <-c.msgCh:
		return m, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		select {
		case m := <-c.msgCh:
			return m, nil
		default:
			return nil, c.getErr()
		}
	}
}

func (c *stdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return c.getErr()
	default:
	}
	if _, err := c.tree.Stdin().Write(b); err != nil {
		return fmt.Errorf("write upstream stdin: %w", err)
	}
	return nil
}

func (c *stdioConn) Close() error {
	c.closeOnce.Do(func() {
		if c.tr.Logger != nil {
			c.tr.Logger.Debug("stdio connection closing", "upstream", c.tr.Upstream, "pid", c.tree.PID())
		}
		close(c.closedCh)
		_ = c.tree.Stdin().Close()
		c.tree.Stop()
		c.finish(errors.New("connection closed"))
	})
	return nil
}

func (c *stdioConn) SessionID() string { return "" }

var _ mcp.Transport = (*StdioTransport)(nil)
var _ mcp.Connection = (*stdioConn)(nil)

var _ = os.Stdin
