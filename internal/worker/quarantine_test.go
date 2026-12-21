package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeFFmpeg(t *testing.T, script string) (binPath, logPath string) {
	t.Helper()
	dir := t.TempDir()
	logPath = filepath.Join(dir, "ffmpeg.log")
	binPath = filepath.Join(dir, "ffmpeg")
	body := "#!/bin/sh\n" +
		"echo \"$*\" >> \"" + logPath + "\"\n" +
		script + "\n"
	if err := os.WriteFile(binPath, []byte(body), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	return binPath, logPath
}

func TestVerifyFFmpegDecodeSplitAndFallback(t *testing.T) {
	origProcs := runtime.GOMAXPROCS(4)
	defer runtime.GOMAXPROCS(origProcs)

	t.Run("long track splits into two overlapping slices", func(t *testing.T) {
		bin, logPath := writeFakeFFmpeg(t, `echo "out_time_us=1000000"; exit 0`)
		checked, err := verifyFFmpegDecode(context.Background(), bin, "/tmp/long.flac", 120000)
		if err != nil || !checked {
			t.Fatalf("expected checked=true, err=nil; got checked=%v err=%v", checked, err)
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 {
			t.Fatalf("expected 2 parallel ffmpeg invocations, got %d:\n%s", len(lines), string(raw))
		}
		joined := string(raw)
		if !strings.Contains(joined, "-t 62.000") || !strings.Contains(joined, "-ss 58.000") {
			t.Fatalf("expected overlapping -t 62.000 and -ss 58.000 args, got:\n%s", joined)
		}
		if !strings.Contains(joined, "-err_detect crccheck") || !strings.Contains(joined, "-map 0:a:0?") || !strings.Contains(joined, "-progress pipe:1") {
			t.Fatalf("missing expected ffmpeg flags in:\n%s", joined)
		}
	})

	t.Run("slice error falls back to full single-pass decode", func(t *testing.T) {
		// Fail only when -ss is passed; succeed on full single-pass decode.
		bin, logPath := writeFakeFFmpeg(t, `
case " $* " in
  *" -ss "*)
    echo "out_time_us=500000"
    echo "seek error" >&2
    exit 1
    ;;
  *" -t "*)
    echo "out_time_us=500000"
    exit 0
    ;;
  *)
    echo "out_time_us=120000000"
    exit 0
    ;;
esac`)
		checked, err := verifyFFmpegDecode(context.Background(), bin, "/tmp/long.flac", 120000)
		if err != nil || !checked {
			t.Fatalf("expected fallback single-pass decode to succeed, got checked=%v err=%v", checked, err)
		}
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read log: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 2 split + 1 fallback invocation (3 total), got %d:\n%s", len(lines), string(raw))
		}
	})

	t.Run("inconclusive slice falls back and propagates real corrupt error", func(t *testing.T) {
		// Split -t returns inconclusive (0 decoded us + exit 1), full pass decodes some audio then errors.
		bin, logPath := writeFakeFFmpeg(t, `
case " $* " in
  *" -t "*)
    echo "startup failure" >&2
    exit 1
    ;;
  *" -ss "*)
    echo "out_time_us=500000"
    exit 0
    ;;
  *)
    echo "out_time_us=4200000"
    echo "corrupt frame" >&2
    exit 1
    ;;
esac`)
		checked, err := verifyFFmpegDecode(context.Background(), bin, "/tmp/bad.flac", 120000)
		if !checked || !errors.Is(err, ErrCorruptAudio) {
			t.Fatalf("expected ErrCorruptAudio from fallback, got checked=%v err=%v", checked, err)
		}
		raw, _ := os.ReadFile(logPath)
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 3 {
			t.Fatalf("expected 3 invocations (2 split + 1 fallback), got %d", len(lines))
		}
	})

	t.Run("short track or saturated concurrency uses single-pass decode", func(t *testing.T) {
		bin, logPath := writeFakeFFmpeg(t, `echo "out_time_us=1000000"; exit 0`)
		checked, err := verifyFFmpegDecode(context.Background(), bin, "/tmp/short.flac", 60000)
		if err != nil || !checked {
			t.Fatalf("short track failed: checked=%v err=%v", checked, err)
		}
		raw, _ := os.ReadFile(logPath)
		if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 1 {
			t.Fatalf("expected 1 invocation for short track, got %d", len(lines))
		}

		// Simulate saturation when GOMAXPROCS=2 and 1 decode is already active.
		prev := runtime.GOMAXPROCS(2)
		defer runtime.GOMAXPROCS(prev)
		activeFFmpegDecodes.Add(1)
		defer activeFFmpegDecodes.Add(-1)
		if canSplitFFmpegDecode(120000) {
			t.Fatalf("expected canSplitFFmpegDecode=false when saturated")
		}
	})
}
