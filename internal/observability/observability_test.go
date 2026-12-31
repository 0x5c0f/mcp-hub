package observability

import (
	"os"
	"strings"
	"testing"
)

func TestSanitizeError(t *testing.T) {
	in := "Post \"http://user:pw@example.com/mcp?api_key=SECRET123&x=1\": dial tcp failed\nsecond line"
	out := SanitizeError(in)
	if strings.Contains(out, "SECRET123") || strings.Contains(out, "user:pw") || strings.Contains(out, "?api_key") || strings.Contains(out, "\n") {
		t.Fatalf("sensitive/newline content leaked: %q", out)
	}
	if !strings.Contains(out, "http://example.com/mcp") || !strings.Contains(out, "; second line") {
		t.Fatalf("unexpected sanitized text: %q", out)
	}
}

func TestSDKAndLevelReload(t *testing.T) {
	SetLevel("error")
	var buf strings.Builder
	// writer and level are process-wide; SetOutput before creating logger
	SetOutput(&buf)
	l2 := NewSDKLogger("error", "json", 512)
	l2.Warn("should be filtered")
	if buf.Len() != 0 {
		t.Fatalf("warn should be filtered at error level: %s", buf.String())
	}
	l2.Error("visible error")
	if !strings.Contains(buf.String(), "visible error") {
		t.Fatalf("expected error log in output: %s", buf.String())
	}
	SetLevel("info")
	SetOutput(os.Stderr)
}
