package registry

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// SanitizeToolPart replaces runs of characters outside [A-Za-z0-9_-] with a
// single '-'. An empty result becomes "tool".
func SanitizeToolPart(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if ok {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := b.String()
	if out == "" {
		return "tool"
	}
	return out
}

// SanitizeServer keeps upstream config names unchanged (already validated)
// but applies the same character rules defensively.
func SanitizeServer(s string) string {
	out := SanitizeToolPart(s)
	return strings.TrimLeft(out, "-_")
}

// ExposedBase returns server__tool truncated to 64 bytes preserving the
// server prefix and complete UTF-8 (names are ASCII after sanitization).
func ExposedBase(server, rawTool string) string {
	s := SanitizeServer(server)
	t := SanitizeToolPart(rawTool)
	prefix := s + "__"
	// server names are validated <=32 ASCII bytes; prefix <=34.
	const maxLen = 64
	if len(prefix) >= maxLen {
		prefix = TruncateUTF8(prefix, maxLen)
		return prefix
	}
	return prefix + TruncateUTF8(t, maxLen-len(prefix))
}

// freeName assigns a unique name for base, appending _2, _3... when needed,
// keeping the result <= 64 bytes.
func freeName(base string, used map[string]int) string {
	const maxLen = 64
	first := TruncateUTF8(base, maxLen)
	n := used[first]
	if n == 0 {
		used[first] = 2
		return first
	}
	for {
		suf := "_" + strconv.Itoa(n)
		name := TruncateUTF8(base, maxLen-len(suf)) + suf
		if used[name] == 0 {
			used[first] = n + 1
			used[name] = 2
			return name
		}
		n++
	}
}

// TruncateUTF8 cuts s to at most max bytes without splitting a UTF-8 rune.
func TruncateUTF8(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	// find largest prefix <= max ending at rune boundary
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
