package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestLogBufferProblemsAckStreamAndRotation(t *testing.T) {
	defer domain.SetLogLevel(domain.GetLogLevel().String())
	domain.SetLogLevel("debug")

	lb := NewLogBuffer(32)
	ch, cancel := lb.Subscribe()
	defer cancel()

	_, _ = lb.Write([]byte("2026/12/13 10:00:00 [STARTUP] version=v1 pid=123\n"))
	_, _ = lb.Write([]byte("2026/12/13 10:00:01 ERROR scan failed on track 1\n"))
	_, _ = lb.Write([]byte("2026/12/13 10:00:02 ERROR scan failed on track 2\n"))
	_, _ = lb.Write([]byte("2026/12/13 10:00:03 DEBUG noisy debug line\n"))

	select {
	case e := <-ch:
		if !e.Boundary {
			t.Fatalf("expected startup entry to be marked Boundary=true")
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for SSE log event")
	}

	if got := len(lb.Entries("INFO+", "", 20)); got != 3 {
		t.Fatalf("INFO+ entries = %d, want 3", got)
	}
	probs := lb.Problems(20)
	if len(probs) != 1 || probs[0].Count != 2 {
		t.Fatalf("expected 1 grouped problem with count 2, got %+v", probs)
	}

	lb.AckProblems()
	if probsAfter := lb.Problems(20); len(probsAfter) != 0 {
		t.Fatalf("expected 0 problems after AckProblems, got %+v", probsAfter)
	}
	if got := DetectLogLevel("WARN subsonic startScan error: round trip failed"); got != "WARN" {
		t.Fatalf("DetectLogLevel(WARN ... error:) = %q, want WARN", got)
	}

	logDir := filepath.Join(t.TempDir(), "logs")
	rw, err := NewRotatingFileWriter(logDir, 64, 2)
	if err != nil {
		t.Fatalf("NewRotatingFileWriter: %v", err)
	}
	defer rw.Close()
	for i := 0; i < 6; i++ {
		_, _ = rw.Write([]byte("2026/12/13 10:00:00 INFO rotation line payload padding\n"))
	}
	if _, err := os.Stat(filepath.Join(logDir, "music-daemon.log.1")); err != nil {
		t.Fatalf("expected rotated log .1 to exist: %v", err)
	}

	// Leading severity prefix is stripped in LogEntry.Message so "| ERROR | ERROR ..." never duplicates.
	parsed := parseLogLine("2026/12/22 10:00:00 ERROR something failed")
	if parsed.Level != "ERROR" || parsed.Message != "something failed" {
		t.Fatalf("parseLogLine = (%q, %q), want (ERROR, 'something failed')", parsed.Level, parsed.Message)
	}
	parsedWarn := parseLogLine("2026/12/22 10:00:00 WARN: slow probe")
	if parsedWarn.Level != "WARN" || parsedWarn.Message != "slow probe" {
		t.Fatalf("parseLogLine warn = (%q, %q), want (WARN, 'slow probe')", parsedWarn.Level, parsedWarn.Message)
	}

	// Corrupt ffmpeg stderr is compacted to a single line and classified.
	if !isCorruptFFmpegError(errors.New("exit status 183"), []byte("line1\nInvalid data found when processing input\n")) {
		t.Fatal("expected Invalid data found when processing input to be classified as corrupt")
	}
	if got := compactFFmpegStderr([]byte("foo\n  bar\r\nbaz")); got != "foo bar baz" {
		t.Fatalf("compactFFmpegStderr = %q, want 'foo bar baz'", got)
	}
}
