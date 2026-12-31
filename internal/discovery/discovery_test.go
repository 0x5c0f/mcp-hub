package discovery

import (
	"testing"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/profile"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testDiscoveryEnv(t *testing.T, n int) (*profile.Evaluation, *registry.View, config.Values) {
	t.Helper()
	st := registry.NewStore()
	var tools []*mcp.Tool
	for i := 0; i < n; i++ {
		name := "create_issue"
		desc := "Create a new issue in the tracker"
		if i > 0 {
			name = "tool_number_" + string(rune('a'+i%26))
			desc = "tool description " + name
		}
		tools = append(tools, &mcp.Tool{
			Name: name, Description: desc,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string"}}},
		})
	}
	st.SetTools("github", "shared", tools, registry.Limits{MaxTools: 1000, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 4096})
	view := st.Build([]registry.UpstreamSpec{{Name: "github", Isolation: "shared", Order: 0}}, []string{"p"})
	loaded, err := config.Parse([]byte("version: 1\nauth:\n  enabled: false\nupstreams:\n  - name: github\n    transport: stdio\n    command: /bin/true\n"))
	if err != nil {
		t.Fatal(err)
	}
	ev := profile.Evaluate(&config.ResolvedProfile{Name: "p", AllowUpstreams: []string{"*"}, AllowTools: []string{"*"}, CollapseEnabled: true, CollapseThreshold: 1}, view, loaded)
	return ev, view, loaded.Vals
}

func TestFindSearchAndSuggestions(t *testing.T) {
	ev, view, vals := testDiscoveryEnv(t, 1)
	res, err := Find(ev, view, vals, Params{Query: "create issue"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Tools) != 1 || res.Tools[0].Name != "github__create_issue" {
		t.Fatalf("unexpected result %+v", res)
	}
	if len(res.Tools[0].InputSchema) == 0 {
		t.Fatal("missing inputSchema")
	}
	// typo -> suggestions only
	res2, err := Find(ev, view, vals, Params{Query: "creat_isue"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Tools) != 0 {
		t.Fatalf("typo query should not auto-match: %+v", res2)
	}
	if len(res2.Suggestions) == 0 {
		t.Fatalf("expected suggestions for typo query")
	}
	// server filter unknown -> empty no suggestions
	res3, _ := Find(ev, view, vals, Params{Query: "create", Server: "nope"})
	if res3.Total != 0 || len(res3.Suggestions) != 0 {
		t.Fatalf("unknown server should be empty: %+v", res3)
	}
}

func TestFindPaginationAndCursor(t *testing.T) {
	ev, view, vals := testDiscoveryEnv(t, 8)
	res, err := Find(ev, view, vals, Params{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 8 || len(res.Tools) != 2 || res.NextCursor == "" {
		t.Fatalf("page1: total=%d len=%d cursor=%q", res.Total, len(res.Tools), res.NextCursor)
	}
	seen := map[string]bool{res.Tools[0].Name: true, res.Tools[1].Name: true}
	cur := res.NextCursor
	for cur != "" {
		r2, err := Find(ev, view, vals, Params{Limit: 2, Cursor: cur})
		if err != nil {
			t.Fatalf("page err: %v", err)
		}
		for _, tl := range r2.Tools {
			if seen[tl.Name] {
				t.Fatalf("duplicate %s", tl.Name)
			}
			seen[tl.Name] = true
		}
		cur = r2.NextCursor
	}
	if len(seen) != 8 {
		t.Fatalf("saw %d tools", len(seen))
	}
	// stale cursor: change store -> gen changes
	st := registry.NewStore()
	_ = st
	// invalid cursor
	if _, err := Find(ev, view, vals, Params{Limit: 2, Cursor: "bm90LWEtY3Vyc29y"}); err == nil {
		t.Fatal("expected invalid cursor error")
	}
	// limit validation
	if _, err := Find(ev, view, vals, Params{Limit: 999}); err == nil {
		t.Fatal("expected limit validation error")
	}
	// query mismatch cursor
	if _, err := Find(ev, view, vals, Params{Limit: 2, Cursor: res.NextCursor, Query: "other"}); err == nil {
		t.Fatal("expected stale cursor on query change")
	}
}

func TestFindEmptyQueryListsAll(t *testing.T) {
	ev, view, vals := testDiscoveryEnv(t, 3)
	res, err := Find(ev, view, vals, Params{Query: "   "})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || len(res.Tools) != 3 {
		t.Fatalf("empty query: %+v", res)
	}
	for i := 1; i < len(res.Tools); i++ {
		if res.Tools[i-1].Name > res.Tools[i].Name {
			t.Fatalf("not sorted")
		}
	}
}
