//go:build !windows

package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestSoak is an opt-in resource-leak soak test. Enable with MCP_HUB_SOAK=1.
// Example:
//
//	MCP_HUB_SOAK=1 MCP_HUB_SOAK_DURATION=10m go test ./tests -run TestSoak -v -timeout 20m
func TestSoak(t *testing.T) {
	if os.Getenv("MCP_HUB_SOAK") != "1" {
		t.Skip("set MCP_HUB_SOAK=1 to run soak test")
	}
	dur := 10 * time.Minute
	if s := os.Getenv("MCP_HUB_SOAK_DURATION"); s != "" {
		if d, err := time.ParseDuration(s); err == nil {
			dur = d
		}
	}
	iterTarget := 0
	if s := os.Getenv("MCP_HUB_SOAK_ITERS"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			iterTarget = n
		}
	}

	up, _ := startMockHTTPUpstream(t, 2, nil)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "stdio.pid")
	token, hash := testToken("default")
	stdio := strings.Replace(stdioYAML(t, "normal", fmt.Sprintf("      HELPER_PID_FILE: %q", pidFile)),
		"idle_timeout: 5m", "idle_timeout: 150ms", 1)
	cfg := fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: soak
      profile: default
      token_hash: "%s"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
process:
  shutdown_grace_period: 200ms
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
%s`, hash, up.URL, stdio)
	hub := startHub(t, cfg)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), dur+2*time.Minute)
	defer cancel()

	// Warm up.
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatalf("warmup list: %v", err)
	}
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "stdio__echo", Arguments: map[string]any{"msg": "warm"}}); err != nil {
		t.Fatalf("warmup call: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	baseG := runtime.NumGoroutine()
	baseFD := countFDs()
	start := time.Now()
	iter, sessions := 0, 0
	for {
		if iterTarget > 0 && iter >= iterTarget {
			break
		}
		if time.Since(start) >= dur {
			break
		}
		iter++
		lctx, lcancel := context.WithTimeout(ctx, 10*time.Second)
		if _, err := sess.ListTools(lctx, nil); err != nil {
			t.Fatalf("iter %d list: %v", iter, err)
		}
		if _, err := sess.CallTool(lctx, &mcp.CallToolParams{Name: "stdio__echo", Arguments: map[string]any{"msg": fmt.Sprintf("i%d", iter)}}); err != nil {
			t.Fatalf("iter %d stdio call: %v", iter, err)
		}
		if _, err := sess.CallTool(lctx, &mcp.CallToolParams{Name: "mock__echo", Arguments: map[string]any{"msg": "h"}}); err != nil {
			t.Fatalf("iter %d http call: %v", iter, err)
		}
		if iter%25 == 0 {
			s2 := hub.connect(t, token)
			if _, err := s2.ListTools(lctx, nil); err != nil {
				t.Fatalf("iter %d new session list: %v", iter, err)
			}
			_ = s2.Close()
			sessions++
		}
		if iter%50 == 0 {
			if loaded, err := parseReload(cfg); err == nil {
				hub.srv.Reload(loaded)
			}
		}
		lcancel()
		time.Sleep(20 * time.Millisecond)
	}
	// Allow idle timers/goroutines to settle.
	time.Sleep(1 * time.Second)
	runtime.GC()
	finalG := runtime.NumGoroutine()
	finalFD := countFDs()
	t.Logf("SOAK SUMMARY duration=%s iterations=%d new_sessions=%d goroutines %d->%d fds %d->%d",
		time.Since(start).Round(time.Second), iter, sessions, baseG, finalG, baseFD, finalFD)
	if finalG > baseG+25 {
		t.Errorf("goroutine growth: %d -> %d", baseG, finalG)
	}
	if finalFD > baseFD+25 {
		t.Errorf("fd growth: %d -> %d", baseFD, finalFD)
	}
}

func countFDs() int {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(ents)
}
