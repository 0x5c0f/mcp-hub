// Package profile implements Profile tool visibility, glob matching and
// collapse decisions as pure functions.
package profile

import (
	"sort"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Match reports whether s matches pattern, where '*' matches any sequence of
// characters (including empty). All other characters are literal.
func Match(pattern, s string) bool {
	pi, si := 0, 0
	star := -1
	match := 0
	for si < len(s) {
		if pi < len(pattern) && pattern[pi] == '*' {
			star = pi
			match = si
			pi++
		} else if pi < len(pattern) && pattern[pi] == s[si] {
			pi++
			si++
		} else if star != -1 {
			pi = star + 1
			match++
			si = match
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func matchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if Match(p, s) {
			return true
		}
	}
	return false
}

// Evaluation is the resolved visibility of tools for one profile.
type Evaluation struct {
	ProfileName      string
	Visible          []registry.ToolDef // all visible tools, sorted by exposed name
	Always           []registry.ToolDef // always_load subset, sorted
	Eligible         []registry.ToolDef // visible minus always, sorted
	Collapsed        bool
	Direct           []registry.ToolDef // exposed directly in tools/list (excludes find_tools/call_tool)
	VisibleByExposed map[string]registry.ToolDef
	AlwaysKeys       map[registry.ToolKey]bool
}

// Evaluate computes visibility for a profile over a registry view.
func Evaluate(p *config.ResolvedProfile, view *registry.View, cfg *config.Loaded) *Evaluation {
	ev := &Evaluation{
		VisibleByExposed: map[string]registry.ToolDef{},
		AlwaysKeys:       map[registry.ToolKey]bool{},
	}
	if p == nil {
		return ev
	}
	ev.ProfileName = p.Name
	if view == nil || cfg == nil {
		return ev
	}

	allowedUp := map[string]bool{}
	for _, up := range p.AllowUpstreams {
		if up == "*" {
			for _, u := range cfg.Upstreams() {
				allowedUp[u.Config.Name] = true
			}
			break
		}
		allowedUp[up] = true
	}

	allowTools := p.AllowTools
	if len(allowTools) == 0 {
		// explicit empty list: nothing allowed
		return ev
	}

	for _, d := range view.ToolsFor(p.Name) {
		if !allowedUp[d.Key.Upstream] {
			continue
		}
		if !matchAny(allowTools, d.ExposedName) {
			continue
		}
		if matchAny(p.DenyTools, d.ExposedName) {
			continue
		}
		always := matchAny(p.AlwaysLoad, d.ExposedName)
		if !always && cfg.Vals.AlwaysLoadVendorMeta {
			always = vendorAlwaysLoad(d.Original)
		}
		if always {
			ev.AlwaysKeys[d.Key] = true
		}
		ev.Visible = append(ev.Visible, d)
		ev.VisibleByExposed[d.ExposedName] = d
	}
	sortDefs(ev.Visible)
	for _, d := range ev.Visible {
		if ev.AlwaysKeys[d.Key] {
			ev.Always = append(ev.Always, d)
		} else {
			ev.Eligible = append(ev.Eligible, d)
		}
	}
	ev.Collapsed = p.CollapseEnabled && len(ev.Eligible) > p.CollapseThreshold
	if ev.Collapsed {
		ev.Direct = append(ev.Direct, ev.Always...)
	} else {
		ev.Direct = append(ev.Direct, ev.Visible...)
	}
	sortDefs(ev.Direct)
	return ev
}

func sortDefs(ds []registry.ToolDef) {
	sort.SliceStable(ds, func(i, j int) bool { return ds[i].ExposedName < ds[j].ExposedName })
}

func vendorAlwaysLoad(t *mcp.Tool) bool {
	if t == nil || t.Meta == nil {
		return false
	}
	if v, ok := t.Meta["anthropic/alwaysLoad"].(bool); ok && v {
		return true
	}
	if v, ok := t.Meta["antigravity/alwaysLoad"].(bool); ok && v {
		return true
	}
	return false
}

// FindVisible finds a visible tool by upstream and raw tool name.
func (ev *Evaluation) FindVisible(upstream, tool string) (registry.ToolDef, bool) {
	for _, d := range ev.Visible {
		if d.Key.Upstream == upstream && d.Key.Tool == tool {
			return d, true
		}
	}
	return registry.ToolDef{}, false
}

// FindVisibleKey finds a visible tool by ToolKey.
func (ev *Evaluation) FindVisibleKey(k registry.ToolKey) (registry.ToolDef, bool) {
	for _, d := range ev.Visible {
		if d.Key == k {
			return d, true
		}
	}
	return registry.ToolDef{}, false
}

// IsDirect reports whether a tool is directly callable via tools/call (not
// hidden by collapse). Always-loaded tools and non-collapsed tools are direct.
func (ev *Evaluation) IsDirect(key registry.ToolKey) bool {
	if !ev.Collapsed {
		return true
	}
	return ev.AlwaysKeys[key]
}
