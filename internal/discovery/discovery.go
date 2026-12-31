// Package discovery implements find_tools search, fuzzy suggestions and
// cursor pagination. It never executes or selects tools.
package discovery

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/0x5c0f/mcp-hub/internal/config"
	"github.com/0x5c0f/mcp-hub/internal/profile"
	"github.com/0x5c0f/mcp-hub/internal/registry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Params struct {
	Query  string
	Server string
	Limit  int
	Cursor string
}

type ToolEntry struct {
	Name         string               `json:"name"`
	Server       string               `json:"server"`
	Tool         string               `json:"tool"`
	Description  string               `json:"description"`
	InputSchema  json.RawMessage      `json:"inputSchema"`
	OutputSchema json.RawMessage      `json:"outputSchema,omitempty"`
	Annotations  *mcp.ToolAnnotations `json:"annotations,omitempty"`
	AlwaysLoad   bool                 `json:"always_load,omitempty"`
}

type Suggestion struct {
	Name        string  `json:"name"`
	Server      string  `json:"server"`
	Tool        string  `json:"tool"`
	Description string  `json:"description"`
	Score       float64 `json:"score"`
}

type Result struct {
	Tools       []ToolEntry  `json:"tools"`
	Total       int          `json:"total"`
	NextCursor  string       `json:"nextCursor,omitempty"`
	Suggestions []Suggestion `json:"suggestions,omitempty"`
}

type cursorData struct {
	Version int    `json:"v"`
	QHash   string `json:"q"`
	Server  string `json:"s,omitempty"`
	Offset  int    `json:"o"`
	Gen     uint64 `json:"g"`
}

var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "to": true, "of": true, "for": true, "and": true,
	"or": true, "in": true, "on": true, "with": true, "is": true, "it": true, "this": true,
	"that": true, "be": true, "by": true, "as": true, "at": true, "from": true, "are": true,
}

func queryHash(q, server string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(q)) + "\x00" + server))
	return hex.EncodeToString(h[:8])
}

func encodeCursor(c cursorData) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (cursorData, error) {
	var c cursorData
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, errors.New("invalid cursor")
	}
	if err := json.Unmarshal(b, &c); err != nil || c.Version != 1 || c.Offset < 0 {
		return c, errors.New("invalid cursor")
	}
	return c, nil
}

// Find performs find_tools over the profile's visible tools.
func Find(ev *profile.Evaluation, view *registry.View, vals config.Values, p Params) (*Result, error) {
	if ev == nil || view == nil {
		return &Result{Tools: []ToolEntry{}, Total: 0}, nil
	}
	limit := p.Limit
	if limit == 0 {
		limit = vals.SearchDefaultLimit
	}
	if limit < 1 || limit > vals.SearchMaxLimit {
		return nil, fmt.Errorf("limit must be between 1 and %d", vals.SearchMaxLimit)
	}
	q := p.Query
	if len(q) > vals.MaxFindQueryBytes {
		q = registry.TruncateUTF8(q, vals.MaxFindQueryBytes)
	}
	server := strings.TrimSpace(p.Server)
	if server != "" {
		found := false
		for _, u := range ev.Visible {
			if u.Key.Upstream == server {
				found = true
				break
			}
		}
		if !found {
			return &Result{Tools: []ToolEntry{}, Total: 0}, nil
		}
	}

	offset := 0
	if p.Cursor != "" {
		c, err := decodeCursor(p.Cursor)
		if err != nil {
			return nil, fmt.Errorf("invalid params: %v", err)
		}
		if c.Gen != view.Gen || c.QHash != queryHash(q, server) {
			return nil, errors.New("invalid params: cursor is stale")
		}
		offset = c.Offset
	}

	// candidate set filtered by server
	var cand []registry.ToolDef
	for _, d := range ev.Visible {
		if server != "" && d.Key.Upstream != server {
			continue
		}
		cand = append(cand, d)
	}
	sort.SliceStable(cand, func(i, j int) bool { return cand[i].ExposedName < cand[j].ExposedName })

	var matched []registry.ToolDef
	trimmedQ := strings.TrimSpace(q)
	if trimmedQ == "" {
		matched = cand
	} else {
		matched = matches(cand, trimmedQ, vals.MaxFindKeys)
	}

	total := len(matched)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := matched[offset:end]

	res := &Result{Tools: []ToolEntry{}, Total: total}
	for _, d := range page {
		res.Tools = append(res.Tools, toEntry(d, ev))
	}
	if end < total {
		res.NextCursor = encodeCursor(cursorData{
			Version: 1,
			QHash:   queryHash(q, server),
			Server:  server,
			Offset:  end,
			Gen:     view.Gen,
		})
	}
	if total == 0 && trimmedQ != "" && server == "" {
		sugs := suggest(ev.Visible, trimmedQ, vals.MaxFindKeys)
		if len(sugs) > 0 {
			res.Suggestions = sugs
		}
	}
	return res, nil
}

func toEntry(d registry.ToolDef, ev *profile.Evaluation) ToolEntry {
	e := ToolEntry{
		Name:        d.ExposedName,
		Server:      d.Key.Upstream,
		Tool:        d.Key.Tool,
		Description: d.Description,
		AlwaysLoad:  ev.AlwaysKeys[d.Key],
	}
	if d.Original != nil {
		if b, err := registry.SchemaBytes(d.Original.InputSchema); err == nil && len(b) > 0 {
			e.InputSchema = json.RawMessage(b)
		} else {
			e.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		if d.Original.OutputSchema != nil {
			if b, err := registry.SchemaBytes(d.Original.OutputSchema); err == nil && len(b) > 0 {
				e.OutputSchema = json.RawMessage(b)
			}
		}
		e.Annotations = d.Original.Annotations
	} else {
		e.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return e
}

// ---- tokenization / matching ----

func tokenize(s string) []string {
	s = strings.ToLower(s)
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func keyWords(query string, maxKeys int) []string {
	toks := tokenize(query)
	seen := map[string]bool{}
	var out []string
	for _, t := range toks {
		if stopWords[t] {
			continue
		}
		if len(t) == 1 && t[0] < 128 {
			continue
		}
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) >= maxKeys {
			break
		}
	}
	return out
}

func stem(w string) string {
	for _, suf := range []string{"ations", "ation", "ating", "ated", "ates", "ate"} {
		if len(w) >= len(suf)+3 && strings.HasSuffix(w, suf) {
			return strings.TrimSuffix(w, suf) + "at"
		}
	}
	return w
}

func tokenMatch(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) >= 4 && strings.HasPrefix(b, a) {
		return true
	}
	if len(b) >= 4 && strings.HasPrefix(a, b) {
		return true
	}
	return stem(a) == stem(b)
}

func containsToken(list []string, w string) bool {
	for _, x := range list {
		if tokenMatch(w, x) {
			return true
		}
	}
	return false
}

type scored struct {
	def   registry.ToolDef
	score int
	exact bool
}

func matches(cand []registry.ToolDef, query string, maxKeys int) []registry.ToolDef {
	keys := keyWords(query, maxKeys)
	if len(keys) == 0 {
		return nil
	}
	qLower := strings.ToLower(strings.TrimSpace(query))
	var out []scored
	for _, d := range cand {
		exposed := strings.ToLower(d.ExposedName)
		rawTool := strings.ToLower(d.Key.Tool)
		exposedToks := tokenize(exposed)
		rawToks := tokenize(d.Key.Tool)
		serverToks := tokenize(d.Key.Upstream)
		descToks := tokenize(d.Description)
		exact := qLower == exposed || qLower == rawTool
		keysCount := len(keys)
		nameHits, rawHits, descHits := 0, 0, 0
		for _, w := range keys {
			named := false
			if containsToken(rawToks, w) {
				named = true
				rawHits++
			} else if containsToken(exposedToks, w) || containsToken(serverToks, w) {
				named = true
			}
			if named {
				nameHits++
			} else if containsToken(descToks, w) {
				descHits++
			}
		}
		got := nameHits + descHits
		if !exact {
			if keysCount == 0 || got*3 < keysCount*2 || (nameHits == 0 && got != keysCount) {
				continue
			}
		}
		score := 3*nameHits + rawHits + descHits
		if exact {
			score += 100
		}
		out = append(out, scored{def: d, score: score, exact: exact})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].def.ExposedName < out[j].def.ExposedName
	})
	res := make([]registry.ToolDef, len(out))
	for i, s := range out {
		res[i] = s.def
	}
	return res
}

func suggest(visible []registry.ToolDef, query string, maxKeys int) []Suggestion {
	keys := keyWords(query, maxKeys)
	if len(keys) == 0 {
		return nil
	}
	type cand struct {
		def   registry.ToolDef
		score float64
	}
	var cs []cand
	for _, d := range visible {
		rawToks := tokenize(d.Key.Tool)
		exposedToks := tokenize(d.ExposedName)
		serverToks := tokenize(d.Key.Upstream)
		score := 0.0
		for _, w := range keys {
			if containsToken(rawToks, w) {
				score += 4
			} else if containsToken(exposedToks, w) {
				score += 2
			} else if containsToken(serverToks, w) {
				score += 1
			}
		}
		if score > 0 {
			cs = append(cs, cand{def: d, score: score})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].def.ExposedName < cs[j].def.ExposedName
	})
	if len(cs) > 5 {
		cs = cs[:5]
	}
	out := make([]Suggestion, 0, len(cs))
	for _, c := range cs {
		desc := c.def.Description
		if len(desc) > 160 {
			desc = registry.TruncateUTF8(desc, 160)
		}
		out = append(out, Suggestion{
			Name:        c.def.ExposedName,
			Server:      c.def.Key.Upstream,
			Tool:        c.def.Key.Tool,
			Description: desc,
			Score:       c.score,
		})
	}
	return out
}

// ValidateLimit checks limit param.
func ValidateLimit(limit int) error {
	if limit < 0 {
		return fmt.Errorf("invalid limit %d", limit)
	}
	_ = strconv.Itoa(0)
	return nil
}
