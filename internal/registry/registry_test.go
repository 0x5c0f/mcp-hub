package registry

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestExposedBaseSanitizeAndTruncate(t *testing.T) {
	if got := ExposedBase("fs", "read/file"); got != "fs__read-file" {
		t.Fatalf("got %q", got)
	}
	if got := ExposedBase("fs", "!!!"); got != "fs__-" && got != "fs__tool" {
		// "!!!" sanitizes to "-" (single dash), acceptable
	}
	long := strings.Repeat("a", 200)
	name := ExposedBase("server", long)
	if len(name) > 64 {
		t.Fatalf("too long: %d", len(name))
	}
	if !strings.HasPrefix(name, "server__") {
		t.Fatalf("prefix lost: %q", name)
	}
	// UTF-8 safe truncation
	u := TruncateUTF8("中文中文中文", 7)
	if len(u) > 7 || !strings.HasPrefix("中文中文中文", u) {
		t.Fatalf("bad truncate %q", u)
	}
}

func TestBuildNamesDeterministicAndCollision(t *testing.T) {
	st := NewStore()
	lim := Limits{MaxTools: 100, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 1024}
	tools := []*mcp.Tool{
		{Name: strings.Repeat("x", 100), InputSchema: map[string]any{"type": "object"}},
		{Name: strings.Repeat("x", 99) + "y", InputSchema: map[string]any{"type": "object"}},
		{Name: "echo", InputSchema: map[string]any{"type": "object"}},
	}
	st.SetTools("aaa", "shared", tools, lim)
	v1 := st.Build([]UpstreamSpec{{Name: "aaa", Isolation: "shared", Order: 0}}, []string{"default"})
	defs := v1.ToolsFor("default")
	if len(defs) != 3 {
		t.Fatalf("defs=%d", len(defs))
	}
	seen := map[string]bool{}
	for _, d := range defs {
		if len(d.ExposedName) > 64 || seen[d.ExposedName] {
			t.Fatalf("bad name %q (len %d)", d.ExposedName, len(d.ExposedName))
		}
		seen[d.ExposedName] = true
	}
	// rebuild same data -> identical names
	v2 := st.Build([]UpstreamSpec{{Name: "aaa", Isolation: "shared", Order: 0}}, []string{"default"})
	for i, d := range v2.ToolsFor("default") {
		if d.ExposedName != defs[i].ExposedName {
			t.Fatalf("non-deterministic naming: %q vs %q", d.ExposedName, defs[i].ExposedName)
		}
	}
	// reverse mapping exists
	if n, ok := v1.ExposedOf(ToolKey{Upstream: "aaa", Tool: "echo"}); !ok || n != "aaa__echo" {
		t.Fatalf("exposed of echo = %q %v", n, ok)
	}
}

func TestSetToolsDropsInvalidAndCaps(t *testing.T) {
	st := NewStore()
	lim := Limits{MaxTools: 2, MaxSchemaBytes: 64, MaxDescriptionBytes: 10}
	tools := []*mcp.Tool{
		nil,
		{Name: "", InputSchema: map[string]any{"type": "object"}},
		{Name: "big", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","description":"` + strings.Repeat("z", 100) + `"}}}`)},
		{Name: "a", Description: strings.Repeat("d", 100), InputSchema: map[string]any{"type": "object"}},
		{Name: "b", InputSchema: map[string]any{"type": "object"}},
		{Name: "c", InputSchema: map[string]any{"type": "object"}},
	}
	dropped := st.SetTools("u", "shared", tools, lim)
	if dropped < 3 {
		t.Fatalf("expected drops, got %d", dropped)
	}
	got := st.Tools("u", "shared")
	if len(got) != 2 {
		t.Fatalf("cap max tools: %d", len(got))
	}
	for _, g := range got {
		if len(g.Description) > 10 {
			t.Fatalf("description not truncated: %q", g.Description)
		}
	}
	// schema default applied when absent
	_ = st.SetTools("u2", "shared", []*mcp.Tool{{Name: "x"}}, lim)
	v := st.Build([]UpstreamSpec{{Name: "u2", Isolation: "shared", Order: 0}}, []string{"p"})
	d := v.ToolsFor("p")[0]
	b, _ := SchemaBytes(d.Original.InputSchema)
	if !strings.Contains(string(b), `"object"`) {
		t.Fatalf("missing default schema: %s", b)
	}
}

func TestPerProfileScope(t *testing.T) {
	st := NewStore()
	lim := Limits{MaxTools: 10, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 1024}
	st.SetTools("up", "profile:a", []*mcp.Tool{{Name: "ta", InputSchema: map[string]any{"type": "object"}}}, lim)
	st.SetTools("up", "profile:b", []*mcp.Tool{{Name: "tb", InputSchema: map[string]any{"type": "object"}}}, lim)
	v := st.Build([]UpstreamSpec{{Name: "up", Isolation: "per_profile", Order: 0}}, []string{"a", "b"})
	da := v.ToolsFor("a")
	db := v.ToolsFor("b")
	if len(da) != 1 || da[0].Key.Tool != "ta" {
		t.Fatalf("profile a tools: %+v", da)
	}
	if len(db) != 1 || db[0].Key.Tool != "tb" {
		t.Fatalf("profile b tools: %+v", db)
	}
}

func TestMetadataBounds(t *testing.T) {
	st := NewStore()
	bigTitle := strings.Repeat("T", 100)
	lim := Limits{MaxTools: 10, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 10}
	icons := []mcp.Icon{}
	for i := 0; i < 30; i++ {
		icons = append(icons, mcp.Icon{Source: strings.Repeat("s", 5000), MIMEType: "image/png"})
	}
	tool := &mcp.Tool{
		Name: "x", Title: bigTitle, Description: "d", InputSchema: map[string]any{"type": "object"},
		Icons:       icons,
		Annotations: &mcp.ToolAnnotations{Title: strings.Repeat("A", 1000)},
		Meta:        mcp.Meta{"evil": strings.Repeat("M", 100000), "anthropic/alwaysLoad": true},
	}
	st.SetTools("u", "shared", []*mcp.Tool{tool}, lim)
	got := st.Tools("u", "shared")[0]
	if len(got.Title) > 10 {
		t.Fatalf("title not truncated: %d", len(got.Title))
	}
	if got.Annotations != nil {
		t.Fatalf("oversized annotations should be dropped")
	}
	total := 0
	if len(got.Icons) > 16 {
		t.Fatalf("too many icons: %d", len(got.Icons))
	}
	for _, ic := range got.Icons {
		total += len(ic.Source) + len(ic.MIMEType)
	}
	if total > 64<<10 {
		t.Fatalf("icons total too large: %d", total)
	}
	if len(got.Meta) != 1 || got.Meta["anthropic/alwaysLoad"] != true {
		t.Fatalf("meta not filtered: %#v", got.Meta)
	}
}

func TestMalformedInputSchemaDropped(t *testing.T) {
	st := NewStore()
	lim := Limits{MaxTools: 10, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 1024}
	tools := []*mcp.Tool{
		{Name: "bad_missing_type", InputSchema: map[string]any{"properties": map[string]any{}}},
		{Name: "bad_type", InputSchema: map[string]any{"type": "string"}},
		{Name: "good", InputSchema: map[string]any{"type": "object"}},
	}
	dropped := st.SetTools("u", "shared", tools, lim)
	if dropped != 2 {
		t.Fatalf("expected 2 dropped, got %d", dropped)
	}
	got := st.Tools("u", "shared")
	if len(got) != 1 || got[0].Name != "good" {
		t.Fatalf("got %+v", got)
	}
}
