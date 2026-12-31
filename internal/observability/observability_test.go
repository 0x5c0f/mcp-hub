package observability

import (
	"context"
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

func TestSDKLoggerFiltersUndeliveredListChanged(t *testing.T) {
	var buf strings.Builder
	SetOutput(&buf)
	defer SetOutput(os.Stderr)
	defer SetLevel("info")
	l := NewSDKLogger("debug", "json", 512)
	l.Warn("calling notifications/tools/list_changed: rejected by transport: undelivered message: stream not connected or already closed")
	if buf.Len() != 0 {
		t.Fatalf("benign list_changed warning was not filtered: %s", buf.String())
	}
	l.Warn("real upstream warning")
	if !strings.Contains(buf.String(), "real upstream warning") {
		t.Fatalf("real warning missing: %s", buf.String())
	}
	// Multi-error / non-matching warnings must not be filtered.
	buf.Reset()
	l.Warn("calling notifications/tools/list_changed: rejected by transport: undelivered message: stream not connected or already closed\njoined real error")
	if !strings.Contains(buf.String(), "joined real error") {
		t.Fatalf("joined warning should not be filtered: %s", buf.String())
	}
}

func TestContextLogger(t *testing.T) {
	var buf strings.Builder
	SetOutput(&buf)
	defer SetOutput(os.Stderr)
	defer SetLevel("info")
	base := NewLoggerTo(&buf, "debug", "json", 512)
	ctx := ContextWithLogger(context.Background(), base.With("request_id", "r1"))
	log := LoggerFromContext(ctx, base)
	log.Info("hello", "k", "v")
	if !strings.Contains(buf.String(), `"request_id":"r1"`) || !strings.Contains(buf.String(), `"msg":"hello"`) {
		t.Fatalf("context logger output missing fields: %s", buf.String())
	}
}
