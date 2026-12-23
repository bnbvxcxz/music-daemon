package app

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestDeduplicatingWriter(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	dw := NewDeduplicatingWriter(&buf, 30*time.Second)
	dw.nowFn = func() time.Time { return now }

	// First WARN is emitted immediately.
	_, _ = dw.Write([]byte("2026/12/23 12:00:00 WARN slskd unreachable\n"))
	// Repeats within window are suppressed.
	_, _ = dw.Write([]byte("2026/12/23 12:00:05 WARN slskd unreachable\n"))
	_, _ = dw.Write([]byte("2026/12/23 12:00:10 WARN slskd unreachable\n"))
	// INFO lines are never suppressed.
	_, _ = dw.Write([]byte("2026/12/23 12:00:11 INFO normal progress\n"))
	_, _ = dw.Write([]byte("2026/12/23 12:00:12 INFO normal progress\n"))
	// PANIC lines are never suppressed.
	_, _ = dw.Write([]byte("2026/12/23 12:00:13 ERROR [PANIC] worker crashed\n"))
	_, _ = dw.Write([]byte("2026/12/23 12:00:14 ERROR [PANIC] worker crashed\n"))

	got := buf.String()
	if strings.Count(got, "WARN slskd unreachable") != 1 {
		t.Fatalf("expected 1 WARN before window expires, got:\n%s", got)
	}
	if strings.Count(got, "INFO normal progress") != 2 {
		t.Fatalf("expected 2 INFO lines, got:\n%s", got)
	}
	if strings.Count(got, "ERROR [PANIC] worker crashed") != 2 {
		t.Fatalf("expected 2 PANIC lines, got:\n%s", got)
	}

	// Advance past window and emit again: summary + new line emitted.
	now = now.Add(35 * time.Second)
	_, _ = dw.Write([]byte("2026/12/23 12:00:35 WARN slskd unreachable\n"))
	got = buf.String()
	if !strings.Contains(got, "[suppressed 2 identical repeat(s)") {
		t.Fatalf("expected suppressed repeat summary, got:\n%s", got)
	}
	if strings.Count(got, "WARN slskd unreachable") != 2 {
		t.Fatalf("expected 2 WARN occurrences after window elapsed, got:\n%s", got)
	}
}
