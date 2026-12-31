//go:build !windows

package tests

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

// TestConcurrentReloadAndCalls exercises hot reload policy updates while
// calls and tool listing run concurrently (run with -race).
func TestConcurrentReloadAndCalls(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 2, nil)
	exe, _ := os.Executable()
	token, hash := testToken("default")
	mk := func(callTimeout, maxConc string) string {
		return fmt.Sprintf(`
version: 1
server:
  listen: "127.0.0.1:0"
auth:
  enabled: true
  tokens:
    - name: tester
      profile: default
      token_hash: "%s"
profiles:
  default:
    allow_upstreams: ["*"]
    allow_tools: ["*"]
    max_concurrency: 0
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
    call_timeout: %s
  - name: stdio
    transport: stdio
    command: %q
    args: ["-test.run=TestHelperProcess", "--"]
    env:
      GO_WANT_STDIO_HELPER: "1"
      HELPER_MODE: "normal"
      TAG: "race"
    call_timeout: %s
    startup_timeout: 3s
    max_concurrency: %s
    idle_timeout: 5m
`, hash, up.URL, callTimeout, exe, callTimeout, maxConc)
	}
	cfgA := mk("5s", "0")
	cfgB := mk("4s", "1")
	hub := startHub(t, cfgA)
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := sess.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}

	loadedA, _ := config.Parse([]byte(cfgA))
	loadedB, _ := config.Parse([]byte(cfgB))
	var wg sync.WaitGroup
	errCh := make(chan error, 32)
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				cctx, ccancel := context.WithTimeout(ctx, 5*time.Second)
				if i%3 == 0 {
					if _, err := sess.ListTools(cctx, nil); err != nil {
						select {
						case errCh <- fmt.Errorf("worker %d list: %w", id, err):
						default:
						}
					}
				} else {
					name := "mock__echo"
					if i%5 == 0 {
						name = "stdio__echo"
					}
					if _, err := sess.CallTool(cctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{"msg": "x"}}); err != nil {
						select {
						case errCh <- fmt.Errorf("worker %d call %s: %w", id, name, err):
						default:
						}
					}
				}
				ccancel()
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			if i%2 == 0 {
				hub.srv.Reload(loadedB)
			} else {
				hub.srv.Reload(loadedA)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent reload error: %v", err)
	}
}
