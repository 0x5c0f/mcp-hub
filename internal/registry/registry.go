// Package registry stores upstream tool definitions, computes stable exposed
// names (<server>__<tool>) and serves immutable per-view snapshots.
package registry

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolKey identifies a tool on its upstream server.
type ToolKey struct {
	Upstream string
	Tool     string
}

// ToolDef is a tool as exposed to downstream clients.
type ToolDef struct {
	Key         ToolKey
	ExposedName string
	Original    *mcp.Tool // raw upstream definition; Name is the raw tool name
	Description string    // truncated description
}

// UpstreamSpec describes an upstream for view building.
type UpstreamSpec struct {
	Name      string
	Isolation string // "shared" or "per_profile"
	Order     int
}

// Limits bounds ingested tool metadata.
type Limits struct {
	MaxTools            int
	MaxSchemaBytes      int
	MaxDescriptionBytes int
}

// Store holds raw tool definitions per upstream and scope.
type Store struct {
	mu    sync.RWMutex
	tools map[string]map[string][]*mcp.Tool // upstream -> scope -> raw tools
	gen   uint64
}

func NewStore() *Store {
	return &Store{tools: map[string]map[string][]*mcp.Tool{}}
}

// Scope returns the instance scope for a profile and isolation mode.
func Scope(isolation, profile string) string {
	if isolation == "per_profile" {
		return "profile:" + profile
	}
	return "shared"
}

// SetTools replaces the tool list of an upstream instance scope.
// Tools that fail basic validation are dropped; the count is returned.
func (s *Store) SetTools(upstream, scope string, tools []*mcp.Tool, lim Limits) (dropped int) {
	if lim.MaxTools <= 0 {
		lim.MaxTools = 1000
	}
	if lim.MaxSchemaBytes <= 0 {
		lim.MaxSchemaBytes = 262144
	}
	if lim.MaxDescriptionBytes <= 0 {
		lim.MaxDescriptionBytes = 8192
	}
	cleaned := make([]*mcp.Tool, 0, len(tools))
	for _, t := range tools {
		if t == nil || t.Name == "" || !utf8.ValidString(t.Name) {
			dropped++
			continue
		}
		if len(cleaned) >= lim.MaxTools {
			dropped++
			continue
		}
		cp := *t
		cp.Description = TruncateUTF8(t.Description, lim.MaxDescriptionBytes)
		cp.Title = TruncateUTF8(t.Title, lim.MaxDescriptionBytes)
		if t.Annotations != nil {
			if b, err := json.Marshal(t.Annotations); err != nil || len(b) > lim.MaxDescriptionBytes*4 {
				cp.Annotations = nil
			}
		}
		if len(t.Icons) > 0 {
			var icons []mcp.Icon
			total := 0
			for _, ic := range t.Icons {
				if len(icons) >= 16 {
					break
				}
				b, err := json.Marshal(ic)
				if err != nil {
					continue
				}
				if total+len(b) > 64<<10 {
					break
				}
				icons = append(icons, ic)
				total += len(b)
			}
			cp.Icons = icons
		}
		if len(t.Meta) > 0 {
			nm := mcp.Meta{}
			for _, k := range []string{"anthropic/alwaysLoad", "antigravity/alwaysLoad"} {
				if v, ok := t.Meta[k].(bool); ok {
					nm[k] = v
				}
			}
			if len(nm) == 0 {
				cp.Meta = nil
			} else {
				cp.Meta = nm
			}
		}
		inBytes, err := SchemaBytes(t.InputSchema)
		if err != nil {
			dropped++
			continue
		}
		if len(inBytes) == 0 {
			inBytes = []byte(`{"type":"object","properties":{}}`)
		}
		if len(inBytes) > lim.MaxSchemaBytes {
			dropped++
			continue
		}
		// The SDK requires tool input schemas rooted at type "object".
		var root map[string]any
		if err := json.Unmarshal(inBytes, &root); err != nil {
			dropped++
			continue
		}
		if typ, ok := root["type"].(string); !ok || typ != "object" {
			// JSON Schema boolean or non-object root cannot be registered.
			if _, isBool := root["type"]; isBool {
				dropped++
				continue
			}
			dropped++
			continue
		}
		cp.InputSchema = json.RawMessage(inBytes)
		if t.OutputSchema != nil {
			outBytes, err := SchemaBytes(t.OutputSchema)
			if err != nil || len(outBytes) == 0 || len(outBytes) > lim.MaxSchemaBytes {
				dropped++
				continue
			}
			cp.OutputSchema = json.RawMessage(outBytes)
		}
		cleaned = append(cleaned, &cp)
	}
	sort.Slice(cleaned, func(i, j int) bool { return cleaned[i].Name < cleaned[j].Name })
	s.mu.Lock()
	m := s.tools[upstream]
	if m == nil {
		m = map[string][]*mcp.Tool{}
		s.tools[upstream] = m
	}
	m[scope] = cleaned
	s.gen++
	s.mu.Unlock()
	return dropped
}

// Tools returns the tools of one upstream/scope.
func (s *Store) Tools(upstream, scope string) []*mcp.Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m := s.tools[upstream]; m != nil {
		return append([]*mcp.Tool(nil), m[scope]...)
	}
	return nil
}

// ClearUpstream removes all scopes of an upstream.
func (s *Store) ClearUpstream(upstream string) {
	s.mu.Lock()
	delete(s.tools, upstream)
	s.gen++
	s.mu.Unlock()
}

// View is an immutable naming/tool view over the store.
type View struct {
	Gen       uint64
	exposed   map[ToolKey]string
	byProfile map[string][]ToolDef
	all       []ToolDef
}

// Build creates an immutable view from the store for the given upstreams and
// profile names. Exposed names are computed over the union of tools of an
// upstream across all scopes, deterministically.
func (s *Store) Build(upstreams []UpstreamSpec, profiles []string) *View {
	s.mu.RLock()
	snap := map[string]map[string][]*mcp.Tool{}
	for up, m := range s.tools {
		mm := map[string][]*mcp.Tool{}
		for sc, ts := range m {
			mm[sc] = append([]*mcp.Tool(nil), ts...)
		}
		snap[up] = mm
	}
	gen := s.gen
	s.mu.RUnlock()

	v := &View{Gen: gen, exposed: map[ToolKey]string{}, byProfile: map[string][]ToolDef{}}

	ups := append([]UpstreamSpec(nil), upstreams...)
	sort.SliceStable(ups, func(i, j int) bool {
		if ups[i].Order != ups[j].Order {
			return ups[i].Order < ups[j].Order
		}
		return ups[i].Name < ups[j].Name
	})

	used := map[string]int{}
	for _, up := range ups {
		nameSet := map[string]struct{}{}
		for _, ts := range snap[up.Name] {
			for _, t := range ts {
				if t != nil {
					nameSet[t.Name] = struct{}{}
				}
			}
		}
		rawNames := make([]string, 0, len(nameSet))
		for n := range nameSet {
			rawNames = append(rawNames, n)
		}
		sort.Strings(rawNames)
		for _, raw := range rawNames {
			base := ExposedBase(up.Name, raw)
			v.exposed[ToolKey{Upstream: up.Name, Tool: raw}] = freeName(base, used)
		}
	}

	for _, prof := range append([]string{""}, profiles...) {
		v.byProfile[prof] = buildProfileDefs(ups, snap, v.exposed, prof)
	}
	v.all = buildAllDefs(ups, snap, v.exposed)
	return v
}

func buildProfileDefs(ups []UpstreamSpec, snap map[string]map[string][]*mcp.Tool, exposed map[ToolKey]string, profile string) []ToolDef {
	var out []ToolDef
	for _, up := range ups {
		scope := Scope(up.Isolation, profile)
		var ts []*mcp.Tool
		if m := snap[up.Name]; m != nil {
			ts = m[scope]
		}
		for _, t := range ts {
			if t == nil {
				continue
			}
			key := ToolKey{Upstream: up.Name, Tool: t.Name}
			exp := exposed[key]
			if exp == "" {
				exp = SanitizeToolPart(t.Name)
			}
			out = append(out, ToolDef{
				Key:         key,
				ExposedName: exp,
				Original:    t,
				Description: t.Description,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ExposedName < out[j].ExposedName })
	return out
}

func buildAllDefs(ups []UpstreamSpec, snap map[string]map[string][]*mcp.Tool, exposed map[ToolKey]string) []ToolDef {
	var out []ToolDef
	seen := map[ToolKey]bool{}
	for _, up := range ups {
		var rawNames []string
		for _, ts := range snap[up.Name] {
			for _, t := range ts {
				if t != nil {
					rawNames = append(rawNames, t.Name)
				}
			}
		}
		sort.Strings(rawNames)
		for _, raw := range rawNames {
			key := ToolKey{Upstream: up.Name, Tool: raw}
			if seen[key] {
				continue
			}
			seen[key] = true
			var orig *mcp.Tool
			for _, ts := range snap[up.Name] {
				for _, t := range ts {
					if t != nil && t.Name == raw {
						orig = t
						break
					}
				}
				if orig != nil {
					break
				}
			}
			if orig == nil {
				continue
			}
			out = append(out, ToolDef{Key: key, ExposedName: exposed[key], Original: orig, Description: orig.Description})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ExposedName < out[j].ExposedName })
	return out
}

// ToolsFor returns the tool definitions for a profile scope (before allow/deny).
func (v *View) ToolsFor(profile string) []ToolDef {
	if v == nil {
		return nil
	}
	return append([]ToolDef(nil), v.byProfile[profile]...)
}

// All returns all tool defs (for diagnostics).
func (v *View) All() []ToolDef {
	if v == nil {
		return nil
	}
	return append([]ToolDef(nil), v.all...)
}

// ExposedOf returns the exposed name for a tool key, if known.
func (v *View) ExposedOf(key ToolKey) (string, bool) {
	if v == nil {
		return "", false
	}
	n, ok := v.exposed[key]
	return n, ok
}

// SchemaBytes returns the canonical JSON bytes of a schema value.
func SchemaBytes(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	switch x := v.(type) {
	case json.RawMessage:
		if len(x) == 0 {
			return nil, nil
		}
		if !json.Valid(x) {
			return nil, fmt.Errorf("invalid raw schema json")
		}
		return append([]byte(nil), x...), nil
	case []byte:
		if len(x) == 0 {
			return nil, nil
		}
		if !json.Valid(x) {
			return nil, fmt.Errorf("invalid schema json")
		}
		return append([]byte(nil), x...), nil
	case string:
		b := []byte(x)
		if len(b) == 0 {
			return nil, nil
		}
		if !json.Valid(b) {
			return nil, fmt.Errorf("invalid schema json string")
		}
		return b, nil
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, err
		}
		if string(b) == "null" {
			return nil, nil
		}
		return b, nil
	}
}
