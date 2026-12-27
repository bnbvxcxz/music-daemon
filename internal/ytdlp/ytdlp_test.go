package ytdlp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

func writeFakeYtdlp(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatalf("write fake yt-dlp: %v", err)
	}
	return bin
}

func TestBuildSearchQueries(t *testing.T) {
	q, fb := BuildSearchQueries(QueryContext{
		ArtistName: "Daft Punk",
		TrackName:  "Get Lucky",
	})
	if len(q) != 2 || q[0] != "Daft Punk Get Lucky" || q[1] != "Daft Punk Get Lucky official audio" {
		t.Fatalf("unexpected queries: %+v", q)
	}
	if fb != "Get Lucky Daft Punk" {
		t.Fatalf("unexpected fallback: %q", fb)
	}

	vaQ, vaFB := BuildSearchQueries(QueryContext{
		ArtistName:    "Various Artists",
		ArtistAliases: []string{"C418"},
		TrackName:     "Sweden",
	})
	if len(vaQ) != 2 || vaQ[0] != "C418 Sweden" || vaFB != "Sweden C418" {
		t.Fatalf("unexpected VA queries: %+v fb=%q", vaQ, vaFB)
	}
}

func TestDownloadRecordingWithFakeBinary(t *testing.T) {
	outDir := t.TempDir()
	cookiesSrc := filepath.Join(t.TempDir(), "cookies.txt")
	if err := os.WriteFile(cookiesSrc, []byte("# Netscape HTTP Cookie File\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	bin := writeFakeYtdlp(t, `
last=""
out=""
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then out="$arg"; fi
  prev="$arg"
  last="$arg"
done
case "$last" in
  ytsearch*)
    echo '{"id":"live1","title":"Get Lucky (Live Stream)","channel":"Random","duration":369,"live_status":"is_live"}'
    echo '{"id":"4D7u5KF7SP8","title":"Get Lucky","channel":"Daft Punk - Topic","duration":369,"webpage_url":"https://www.youtube.com/watch?v=4D7u5KF7SP8"}'
    ;;
  https://www.youtube.com/watch?v=4D7u5KF7SP8)
    dest=$(echo "$out" | sed 's/%(id)s/4D7u5KF7SP8/; s/%(ext)s/m4a/')
    printf "fake-m4a" > "$dest"
    echo "$dest"
    ;;
  *)
    echo "unexpected arg: $last" >&2
    exit 1
    ;;
esac
`)

	client := NewClient(WithBinary(bin), WithCookiesPath(cookiesSrc))
	req := matcher.TrackRequest{
		Title:      "Get Lucky",
		Artists:    []string{"Daft Punk"},
		DurationMS: 369000,
	}
	outcome, err := client.DownloadRecording(context.Background(), req, QueryContext{
		ArtistName: "Daft Punk",
		TrackName:  "Get Lucky",
	}, outDir)
	if err != nil {
		t.Fatalf("DownloadRecording failed: %v", err)
	}
	if outcome.Result.ID != "4D7u5KF7SP8" {
		t.Fatalf("unexpected selected ID: %q", outcome.Result.ID)
	}
	if _, err := os.Stat(outcome.FilePath); err != nil {
		t.Fatalf("downloaded file missing at %s: %v", outcome.FilePath, err)
	}
}

func TestRateLimitAndBotCheckErrors(t *testing.T) {
	rateBin := writeFakeYtdlp(t, `
echo "ERROR: HTTP Error 429: Too Many Requests" >&2
exit 1
`)
	rc := NewClient(WithBinary(rateBin))
	_, err := rc.Search(context.Background(), "test", 5)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
	// Subsequent call should trip cooldown immediately.
	_, err = rc.Search(context.Background(), "test", 5)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected cached ErrRateLimited, got %v", err)
	}

	botBin := writeFakeYtdlp(t, `
echo "ERROR: Sign in to confirm you're not a bot" >&2
exit 1
`)
	bc := NewClient(WithBinary(botBin))
	_, err = bc.Search(context.Background(), "test", 5)
	if !errors.Is(err, ErrBotCheck) {
		t.Fatalf("expected ErrBotCheck, got %v", err)
	}

	forbidBin := writeFakeYtdlp(t, `
echo "ERROR: HTTP Error 403: Forbidden" >&2
exit 1
`)
	fc := NewClient(WithBinary(forbidBin))
	_, err = fc.Search(context.Background(), "test", 5)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on 403, got %v", err)
	}
	// Subsequent call trips cooldown immediately with ErrForbidden.
	_, err = fc.Search(context.Background(), "test", 5)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected cached ErrForbidden cooldown, got %v", err)
	}
}

func TestSearchDropsFlatPlaylistCookiesIsolationPartCleanupAndFallthrough(t *testing.T) {
	outDir := t.TempDir()
	cookiesSrc := filepath.Join(t.TempDir(), "cookies.txt")
	if err := os.WriteFile(cookiesSrc, []byte("# Netscape cookie\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(t.TempDir(), "args.log")

	bin := writeFakeYtdlp(t, `
echo "$*" >> `+argsLog+`
out=""
cookies=""
prev=""
last=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then out="$arg"; fi
  if [ "$prev" = "--cookies" ]; then cookies="$arg"; fi
  prev="$arg"
  last="$arg"
done
case "$last" in
  ytsearch*)
    echo '{"id":"vid1","title":"Roygbiv","channel":"Boards of Canada","description":"ISRC GBBPW9800105","duration":151,"webpage_url":"https://www.youtube.com/watch?v=vid1"}'
    echo '{"id":"vid2","title":"Roygbiv","channel":"Boards of Canada","duration":151,"webpage_url":"https://www.youtube.com/watch?v=vid2"}'
    ;;
  https://www.youtube.com/watch?v=vid1)
    part=$(echo "$out" | sed 's/%(id)s/vid1/; s/%(ext)s/m4a.part/')
    ytdl=$(echo "$out" | sed 's/%(id)s/vid1/; s/%(ext)s/m4a.ytdl/')
    printf "partial" > "$part"
    printf "{}" > "$ytdl"
    echo "ERROR: Video unavailable" >&2
    exit 1
    ;;
  https://www.youtube.com/watch?v=vid2)
    if [ ! -f "$cookies" ] || [ "$cookies" = "`+cookiesSrc+`" ]; then
      echo "cookies not isolated: $cookies" >&2
      exit 1
    fi
    dest=$(echo "$out" | sed 's/%(id)s/vid2/; s/%(ext)s/m4a/')
    printf "ok-audio" > "$dest"
    echo "ignored debug line"
    echo "$dest"
    ;;
  *)
    exit 1
    ;;
esac
`)

	client := NewClient(WithBinary(bin), WithCookiesPath(cookiesSrc))
	req := matcher.TrackRequest{
		Title:      "Roygbiv",
		Artists:    []string{"Boards of Canada"},
		DurationMS: 151000,
		ISRC:       "GBBPW9800105",
	}
	outcome, err := client.DownloadRecording(context.Background(), req, QueryContext{
		ArtistName: "Boards of Canada",
		TrackName:  "Roygbiv",
	}, outDir)
	if err != nil {
		t.Fatalf("DownloadRecording fallthrough failed: %v", err)
	}
	if outcome.Result.ID != "vid2" {
		t.Fatalf("expected fallthrough to vid2, got %q", outcome.Result.ID)
	}
	if filepath.Dir(outcome.FilePath) != outDir {
		t.Fatalf("expected final moved file in %s, got %s", outDir, outcome.FilePath)
	}
	// Verify no .part, .ytdl, or attempt temp dirs remain.
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "vid2.m4a" {
		t.Fatalf("expected only vid2.m4a in outDir, got %+v", entries)
	}
	rawLog, _ := os.ReadFile(argsLog)
	logStr := string(rawLog)
	if strings.Contains(logStr, "--flat-playlist") {
		t.Fatalf("expected --flat-playlist omitted, args=%q", logStr)
	}
	if !strings.Contains(logStr, "--no-progress") {
		t.Fatalf("expected --no-progress set, args=%q", logStr)
	}
}

func TestRunRechecksLimitedUntilAfterSemaphore(t *testing.T) {
	bin := writeFakeYtdlp(t, `
echo "should not execute" >&2
exit 1
`)
	client := NewClient(WithBinary(bin))
	client.sem = make(chan struct{}, 1)
	client.sem <- struct{}{} // hold the sole slot

	errCh := make(chan error, 1)
	go func() {
		_, err := client.run(context.Background(), []string{"--version"})
		errCh <- err
	}()

	time.Sleep(20 * time.Millisecond)
	client.mu.Lock()
	client.limitedUntil = time.Now().Add(time.Minute)
	client.limitErr = ErrRateLimited
	client.mu.Unlock()
	<-client.sem // release slot after cooldown is set

	err := <-errCh
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited without running binary, got %v", err)
	}
}

func TestRunKillsProcessGroupAndCapsOutput(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "bg.pid")
	bin := writeFakeYtdlp(t, `
sleep 30 &
echo $! > "`+pidFile+`"
wait
`)
	client := NewClient(WithBinary(bin))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := client.run(ctx, []string{"--version"})
	if err == nil {
		t.Fatal("expected timeout error from run")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("run took too long to kill process group: %v", time.Since(start))
	}

	// Verify limitedBuffer caps at limit while reporting full len(p).
	var lb limitedBuffer
	lb.limit = 5
	n, wErr := lb.Write([]byte("0123456789"))
	if wErr != nil || n != 10 || lb.String() != "01234" {
		t.Fatalf("limitedBuffer = (%d, %v, %q), want (10, nil, \"01234\")", n, wErr, lb.String())
	}
}
