//go:build !windows

package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/0x5c0f/mcp-hub/internal/config"
)

func findToolsLimitSchema(t *testing.T, tools []*mcp.Tool) (def, max int) {
	t.Helper()
	for _, tl := range tools {
		if tl.Name != "find_tools" {
			continue
		}
		raw, err := json.Marshal(tl.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties struct {
				Limit struct {
					Maximum int `json:"maximum"`
					Default int `json:"default"`
				} `json:"limit"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("find_tools schema: %v", err)
		}
		return schema.Properties.Limit.Default, schema.Properties.Limit.Maximum
	}
	t.Fatalf("find_tools not exposed in %v", names(tools))
	return 0, 0
}

func TestFindToolsSchemaFollowsConfigHotReload(t *testing.T) {
	up, _ := startMockHTTPUpstream(t, 1, nil)
	token, hash := testToken("default")
	cfg := func(def, max int) string {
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
    collapse:
      enabled: true
      threshold: 0
tools:
  search_default_limit: %d
  search_max_limit: %d
upstreams:
  - name: mock
    transport: streamable_http
    url: "%s/mcp"
    allow_private: true
`, hash, def, max, up.URL)
	}
	hub := startHub(t, cfg(3, 7))
	sess := hub.connect(t, token)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	res, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if def, max := findToolsLimitSchema(t, res.Tools); def != 3 || max != 7 {
		t.Fatalf("initial find_tools schema = default %d max %d, want 3/7", def, max)
	}
	loaded, err := config.Parse([]byte(cfg(2, 9)))
	if err != nil {
		t.Fatal(err)
	}
	hub.srv.Reload(loaded)
	// A fresh MCP session sees the updated schema immediately. Existing
	// 2026-07-28 sessions may keep their cached tools/list result until
	// tools.list_ttl expires or a subscribed list_changed notification arrives.
	sess2 := hub.connect(t, token)
	res, err = sess2.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if def, max := findToolsLimitSchema(t, res.Tools); def != 2 || max != 9 {
		t.Fatalf("reloaded find_tools schema = default %d max %d, want 2/9", def, max)
	}
}
