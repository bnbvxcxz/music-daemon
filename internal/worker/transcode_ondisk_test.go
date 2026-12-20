package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestNormalizeOnDiskTranscodeMode(t *testing.T) {
	cases := map[string]string{
		"":              "",
		"off":           "",
		"FLAC-STANDARD": "flac-standard",
		"opus":          "opus",
		"MP3":           "mp3",
		"unknown":       "",
	}
	for in, want := range cases {
		if got := NormalizeOnDiskTranscodeMode(in); got != want {
			t.Fatalf("NormalizeOnDiskTranscodeMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTranscodeStagedAudioModesAndPathGuard(t *testing.T) {
	tmp := t.TempDir()
	roDir := filepath.Join(tmp, "ro")
	rwDir := filepath.Join(tmp, "rw")
	_ = os.MkdirAll(roDir, 0o755)
	_ = os.MkdirAll(rwDir, 0o755)
	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})

	argsLog := filepath.Join(tmp, "ffmpeg-args.txt")
	fakeFFmpeg := filepath.Join(tmp, "ffmpeg")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> " + argsLog + "\n" +
		"for last do :; done\n" +
		"printf 'transcoded-bytes' > \"$last\"\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Read-only path must be rejected by PathGuard.
	roFile := filepath.Join(roDir, "track.flac")
	_ = os.WriteFile(roFile, []byte("flac"), 0o644)
	if _, err := TranscodeStagedAudio(context.Background(), fakeFFmpeg, roFile, TranscodeModeOpus, tagger.AudioTags{BitDepth: 24, SampleRate: 96000}, guard); err == nil {
		t.Fatal("expected PathGuard error on read-only path")
	}

	// 2. 16-bit/44.1kHz FLAC is a no-op under flac-standard.
	stdFile := filepath.Join(rwDir, "std.flac")
	_ = os.WriteFile(stdFile, []byte("flac"), 0o644)
	gotStd, err := TranscodeStagedAudio(context.Background(), fakeFFmpeg, stdFile, TranscodeModeFLACStandard, tagger.AudioTags{BitDepth: 16, SampleRate: 44100}, guard)
	if err != nil || gotStd != stdFile {
		t.Fatalf("expected no-op for 16/44.1 under flac-standard, got (%q, %v)", gotStd, err)
	}

	// 3. Hi-res 24/96 FLAC is downsampled under flac-standard.
	hiResFile := filepath.Join(rwDir, "hires.flac")
	_ = os.WriteFile(hiResFile, []byte("flac-hires"), 0o644)
	gotHiRes, err := TranscodeStagedAudio(context.Background(), fakeFFmpeg, hiResFile, TranscodeModeFLACStandard, tagger.AudioTags{BitDepth: 24, SampleRate: 96000}, guard)
	if err != nil || gotHiRes != hiResFile {
		t.Fatalf("downsample flac-standard = (%q, %v)", gotHiRes, err)
	}

	// 4. FLAC -> Opus replaces .flac with .opus and removes original .flac.
	opusSrc := filepath.Join(rwDir, "to_opus.flac")
	_ = os.WriteFile(opusSrc, []byte("flac"), 0o644)
	gotOpus, err := TranscodeStagedAudio(context.Background(), fakeFFmpeg, opusSrc, TranscodeModeOpus, tagger.AudioTags{BitDepth: 16, SampleRate: 44100}, guard)
	if err != nil {
		t.Fatalf("transcode opus: %v", err)
	}
	if filepath.Ext(gotOpus) != ".opus" {
		t.Fatalf("expected .opus extension, got %q", gotOpus)
	}
	if _, statErr := os.Stat(opusSrc); !os.IsNotExist(statErr) {
		t.Fatalf("expected original %s to be removed after opus transcode", opusSrc)
	}

	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logged)
	if !strings.Contains(logStr, "-sample_fmt s16 -ar 44100") {
		t.Fatalf("expected flac-standard downsample args in %q", logStr)
	}
	if !strings.Contains(logStr, "-c:a libopus -b:a 192k") {
		t.Fatalf("expected opus args in %q", logStr)
	}
}
