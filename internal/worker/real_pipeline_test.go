package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestWorkerRealAudioQuarantineCoverEmbedHygieneAndFingerprint(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stagingDir := filepath.Join(root, "staging")
	albumDir := filepath.Join(musicDir, "Sine Artist", "Test Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	flacPath := filepath.Join(albumDir, "01 - Tone.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "anoisesrc=d=4:c=pink:r=44100",
		flacPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate test flac: %v (%s)", err, out)
	}

	coverPath := filepath.Join(albumDir, "cover.jpg")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=green:s=64x64",
		"-frames:v", "1",
		coverPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate test cover.jpg: %v (%s)", err, out)
	}
	coverBytes, err := os.ReadFile(coverPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// 1. Real QuarantineValidator with FFmpegStreamChecker.
	val := NewQuarantineValidator()
	probe, err := val.ValidateWithContext(ctx, flacPath, 4000, "Tone")
	if err != nil {
		t.Fatalf("ValidateWithContext real FLAC: %v", err)
	}
	if !probe.HasAudioStream || probe.DurationMS < 3500 {
		t.Fatalf("unexpected StreamProbe for real FLAC: %+v", probe)
	}

	fakeFlac := filepath.Join(stagingDir, "corrupt.flac")
	if err := os.WriteFile(fakeFlac, []byte("<!doctype html>not audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := val.ValidateWithContext(ctx, fakeFlac, 0, "Corrupt"); err == nil {
		t.Fatal("expected ValidateWithContext to reject HTML payload disguised as FLAC")
	}

	// 2. Real FFmpegTagBackend WriteTags + WriteCoverArt + hasEmbeddedCover.
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	backend := NewFFmpegTagBackend()
	title := "Tone"
	artist := "Sine Artist"
	album := "Test Album"
	trackNo := 1
	if err := backend.WriteTags(ctx, flacPath, tagger.TagPatch{
		Title:       &title,
		Artist:      &artist,
		Album:       &album,
		TrackNumber: &trackNo,
	}); err != nil {
		t.Fatalf("WriteTags: %v", err)
	}
	if err := backend.WriteCoverArt(ctx, flacPath, coverBytes, ".jpg"); err != nil {
		t.Fatalf("WriteCoverArt: %v", err)
	}
	if !hasEmbeddedCover(ctx, "ffprobe", flacPath) {
		t.Fatal("expected hasEmbeddedCover=true after WriteCoverArt")
	}

	// 3. Real ApplyTrackHygiene preserves embedded cover and writes ReplayGain tags.
	hyg := DefaultHygieneConfig()
	hyg.EnableReplayGain = true
	if err := ApplyTrackHygiene(ctx, flacPath, hyg, guard, backend); err != nil {
		t.Fatalf("ApplyTrackHygiene: %v", err)
	}
	if !hasEmbeddedCover(ctx, "ffprobe", flacPath) {
		t.Fatal("expected embedded cover preserved after ApplyTrackHygiene")
	}

	// 4. Real Chromaprint fpcalc check when fpcalc is installed on PATH.
	if _, err := exec.LookPath("fpcalc"); err == nil {
		dur, fp, err := FingerprintFile(ctx, "fpcalc", flacPath)
		if err != nil {
			t.Fatalf("FingerprintFile real fpcalc: %v", err)
		}
		if dur < 2 || fp == "" {
			t.Fatalf("unexpected real fpcalc result: dur=%d fp_len=%d", dur, len(fp))
		}
	}
}
