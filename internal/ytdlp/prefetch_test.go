package ytdlp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func writeFakeYtdlpScript(t *testing.T, dir string, calls *atomic.Int32, logPath string, stderr string, exitCode int) string {
	t.Helper()
	script := filepath.Join(dir, "yt-dlp")
	body := fmt.Sprintf(`#!/usr/bin/env bash
echo "call" >> %q
if [ %d -ne 0 ]; then
  echo %q >&2
  exit %d
fi
echo '{"id":"vid123","title":"Artist - Song","channel":"Artist","duration":180}'
`, logPath, exitCode, stderr, exitCode)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestPrefetchLookaheadGatingCooldownAndCacheReuse(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	var calls atomic.Int32
	bin := writeFakeYtdlpScript(t, dir, &calls, logPath, "", 0)

	now := time.Unix(1_700_000_000, 0)
	cli := NewClient(WithBinary(bin))
	cli.prefetchCache = NewPrefetchCache(5*time.Minute, 2, 10*time.Second, func() time.Time { return now })

	upcoming := []QueryContext{
		{ArtistName: "Artist A", TrackName: "Track 1"},
		{ArtistName: "Artist B", TrackName: "Track 2"},
	}

	// 1. Skips when slskd is primary (ytdlpPrimary=false).
	if n := cli.PrefetchLookahead(context.Background(), upcoming, false); n != 0 {
		t.Fatalf("expected 0 prefetches when ytdlpPrimary=false, got %d", n)
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("expected yt-dlp binary not to be invoked when ytdlpPrimary=false")
	}

	// 2. When ytdlpPrimary=true, prefetches first item and stops due to cooldown (no aggressive scraping).
	if n := cli.PrefetchLookahead(context.Background(), upcoming, true); n != 1 {
		t.Fatalf("expected 1 prefetch before cooldown, got %d", n)
	}

	// 3. Subsequent Search reuses prefetched cache entry without invoking yt-dlp again.
	res, err := cli.Search(context.Background(), "Artist A Track 1", defaultSearchLimit)
	if err != nil || len(res) != 1 || res[0].ID != "vid123" {
		t.Fatalf("expected cached prefetch hit, got res=%+v err=%v", res, err)
	}
	rawLog, _ := os.ReadFile(logPath)
	if len(rawLog) == 0 {
		t.Fatal("expected 1 yt-dlp invocation")
	}
	// Only 1 line in logPath!
	if count := len(splitNonEmptyLines(string(rawLog))); count != 1 {
		t.Fatalf("expected exactly 1 yt-dlp call, got %d", count)
	}

	// 4. Skips when YouTube is rate-limited.
	now = now.Add(20 * time.Second)
	cli.mu.Lock()
	cli.limitedUntil = time.Now().Add(5 * time.Minute)
	cli.mu.Unlock()
	if n := cli.PrefetchLookahead(context.Background(), upcoming[1:], true); n != 0 {
		t.Fatalf("expected 0 prefetches while rate-limited, got %d", n)
	}
}

func splitNonEmptyLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
