package profile

import (
	"testing"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMatchPatterns(t *testing.T) {
	cases := []struct {
		p, s string
		ok   bool
	}{
		{"*", "anything", true},
		{"github__*", "github__read", true},
		{"github__*", "gitlab__read", false},
		{"exact__tool", "exact__tool", true},
		{"a*b*c", "axxbxc", true},
		{"a*b*c", "axxbx", false},
		{"", "", true},
		{"", "x", false},
		{"literal__[x]", "literal__[x]", true},
	}
	for _, c := range cases {
		if got := Match(c.p, c.s); got != c.ok {
			t.Errorf("Match(%q,%q)=%v want %v", c.p, c.s, got, c.ok)
		}
	}
}

func testView(t *testing.T) *registry.View {
	t.Helper()
	st := registry.NewStore()
	lim := registry.Limits{MaxTools: 1000, MaxSchemaBytes: 1 << 20, MaxDescriptionBytes: 4096}
	tools := []*mcp.Tool{}
	for i := 0; i < 12; i++ {
		name := "t" + string(rune('a'+i))
		tools = append(tools, &mcp.Tool{
			Name: name, Description: "desc " + name,
			InputSchema: map[string]any{"type": "object"},
			Meta:        mcp.Meta{},
		})
	}
	tools[0].Meta["anthropic/alwaysLoad"] = true
	st.SetTools("up", "shared", tools, lim)
	st.SetTools("other", "shared", []*mcp.Tool{{Name: "x", Description: "x", InputSchema: map[string]any{"type": "object"}}}, lim)
	return st.Build([]registry.UpstreamSpec{{Name: "up", Isolation: "shared", Order: 0}, {Name: "other", Isolation: "shared", Order: 1}}, []string{"p"})
}

func mkConfig() *config.Loaded {
	// Build a minimal Loaded via YAML to get consistent values.
	cfg := `version: 1
auth:
  enabled: false
profiles:
  p:
    allow_tools: ["*"]
upstreams:
  - name: up
    transport: stdio
    command: /bin/true
  - name: other
    transport: stdio
    command: /bin/true
`
	l, _ := config.Parse([]byte(cfg))
	return l
}

func TestEvaluateVisibilityCollapseAlwaysLoad(t *testing.T) {
	l := mkConfig()
	l.Vals.AlwaysLoadVendorMeta = true
	v := testView(t)
	p := &config.ResolvedProfile{
		Name: "p", AllowUpstreams: []string{"*"}, AllowTools: []string{"*"},
		CollapseEnabled: true, CollapseThreshold: 10, MaxConcurrency: 8,
	}
	ev := Evaluate(p, v, l)
	if len(ev.Visible) != 13 {
		t.Fatalf("visible=%d", len(ev.Visible))
	}
	// up has 12 tools, one always; other adds 1 => eligible 12 > 10 -> collapse
	if !ev.Collapsed {
		t.Fatal("expected collapsed")
	}
	if len(ev.Direct) != 13-12 {
		t.Fatalf("direct should only be always loaded tool, got %d", len(ev.Direct))
	}
	if len(ev.Always) != 1 {
		t.Fatalf("always=%d", len(ev.Always))
	}
	// deny/allow filtering
	p2 := &config.ResolvedProfile{
		Name: "p", AllowUpstreams: []string{"up"}, AllowTools: []string{"up__t*"},
		DenyTools: []string{"up__tb"}, CollapseEnabled: false, CollapseThreshold: 10,
	}
	ev2 := Evaluate(p2, v, l)
	if len(ev2.Visible) != 11 {
		t.Fatalf("p2 visible=%d", len(ev2.Visible))
	}
	for _, d := range ev2.Visible {
		if d.ExposedName == "up__tb" || d.Key.Upstream != "up" {
			t.Fatalf("unexpected visible %v", d.ExposedName)
		}
	}
	// explicit empty allow_tools -> nothing
	p3 := &config.ResolvedProfile{Name: "p", AllowUpstreams: []string{"*"}, AllowTools: []string{}, CollapseEnabled: true, CollapseThreshold: 10}
	ev3 := Evaluate(p3, v, l)
	if len(ev3.Visible) != 0 || ev3.Collapsed {
		t.Fatalf("empty allow_tools should hide all: %+v", ev3)
	}
	// vendor meta honor
	l.Vals.AlwaysLoadVendorMeta = false
	p4 := &config.ResolvedProfile{Name: "p", AllowUpstreams: []string{"up"}, AllowTools: []string{"*"}, CollapseEnabled: true, CollapseThreshold: 10}
	ev4 := Evaluate(p4, v, l)
	if len(ev4.Always) != 0 {
		t.Fatalf("vendor meta should be ignored by default")
	}
	l.Vals.AlwaysLoadVendorMeta = true
	ev5 := Evaluate(p4, v, l)
	if len(ev5.Always) != 1 || ev5.Always[0].ExposedName != "up__ta" {
		t.Fatalf("vendor meta should mark always: %+v", ev5.Always)
	}
}

func TestAlwaysLoadConfigOverridesThreshold(t *testing.T) {
	l := mkConfig()
	l.Vals.AlwaysLoadVendorMeta = true
	v := testView(t)
	p := &config.ResolvedProfile{
		Name: "p", AllowUpstreams: []string{"*"}, AllowTools: []string{"*"},
		AlwaysLoad: []string{"up__t*"}, CollapseEnabled: true, CollapseThreshold: 10,
	}
	ev := Evaluate(p, v, l)
	// all up tools always -> eligible=1 (other__x) <= 10 => not collapsed
	if ev.Collapsed {
		t.Fatal("should not collapse when eligible <= threshold")
	}
	if len(ev.Always) != 12 {
		t.Fatalf("always=%d", len(ev.Always))
	}
}

func TestEvaluateNilProfileNoPanic(t *testing.T) {
	v := testView(t)
	ev := Evaluate(nil, v, mkConfig())
	if ev == nil || len(ev.Visible) != 0 {
		t.Fatalf("nil profile evaluation unexpected: %+v", ev)
	}
}
