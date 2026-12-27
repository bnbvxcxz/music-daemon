package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestQuarantineArtifactCollisionAndEXDEVAndErrorPreservation(t *testing.T) {
	tmp := t.TempDir()
	qDir := filepath.Join(tmp, "quarantine")
	src1 := filepath.Join(tmp, "01 - Intro.flac")
	src2 := filepath.Join(tmp, "sub", "01 - Intro.flac")
	if err := os.MkdirAll(filepath.Dir(src2), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src1, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}

	// First quarantine succeeds at base name.
	dst1, err := QuarantineArtifact(src1, qDir)
	if err != nil {
		t.Fatalf("first QuarantineArtifact err: %v", err)
	}

	// Second quarantine with same basename must not overwrite dst1.
	dst2, err := QuarantineArtifact(src2, qDir)
	if err != nil {
		t.Fatalf("second QuarantineArtifact err: %v", err)
	}
	if dst1 == dst2 {
		t.Fatalf("expected unique quarantine path on collision, both got %q", dst1)
	}
	b1, err := os.ReadFile(dst1)
	if err != nil || string(b1) != "first" {
		t.Fatalf("dst1 overwritten or unreadable: %q (%v)", string(b1), err)
	}
	b2, err := os.ReadFile(dst2)
	if err != nil || string(b2) != "second" {
		t.Fatalf("dst2 unreadable: %q (%v)", string(b2), err)
	}

	// Simulate EXDEV: copies, preserves contents, removes source.
	srcEXDEV := filepath.Join(tmp, "exdev.flac")
	if err := os.WriteFile(srcEXDEV, []byte("cross-dev"), 0o640); err != nil {
		t.Fatal(err)
	}
	origRename := quarantineRename
	t.Cleanup(func() { quarantineRename = origRename })
	quarantineRename = func(_, _ string) error { return syscall.EXDEV }

	dstEXDEV, err := QuarantineArtifact(srcEXDEV, qDir)
	if err != nil {
		t.Fatalf("EXDEV QuarantineArtifact err: %v", err)
	}
	if _, err := os.Stat(srcEXDEV); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected source removed after EXDEV copy, got err=%v", err)
	}
	got, err := os.ReadFile(dstEXDEV)
	if err != nil || string(got) != "cross-dev" {
		t.Fatalf("EXDEV dst content = %q (%v)", string(got), err)
	}

	// Simulate non-EXDEV rename error: source must NOT be deleted.
	srcErr := filepath.Join(tmp, "keep.flac")
	if err := os.WriteFile(srcErr, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	quarantineRename = func(_, _ string) error { return errors.New("permission denied") }
	if _, err := QuarantineArtifact(srcErr, qDir); err == nil {
		t.Fatal("expected error from failing rename")
	}
	if _, err := os.Stat(srcErr); err != nil {
		t.Fatalf("source file was deleted on rename error: %v", err)
	}
}

func TestHygieneFFmpegPreservesVideoStreamAndFileMode(t *testing.T) {
	tmp := t.TempDir()
	argsLog := filepath.Join(tmp, "ffmpeg-args.txt")
	fakeFFmpeg := filepath.Join(tmp, "ffmpeg")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > " + argsLog + "\n" +
		"for last in \"$@\"; do :; done\n" +
		"printf 'audio' > \"$last\"\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	audio := filepath.Join(tmp, "track.flac")
	if err := os.WriteFile(audio, []byte("orig"), 0o640); err != nil {
		t.Fatal(err)
	}

	if err := stripMetadataKeys(context.Background(), fakeFFmpeg, audio, []string{"COMMENT"}, tagger.NewPathGuard([]string{tmp}, nil)); err != nil {
		t.Fatalf("stripMetadataKeys err: %v", err)
	}
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawArgs), "0:v?") || !strings.Contains(string(rawArgs), "-c:v") {
		t.Fatalf("stripMetadataKeys missing cover-art stream preservation flags:\n%s", string(rawArgs))
	}
	info, err := os.Stat(audio)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("stripMetadataKeys mode = %o, want 0640", info.Mode().Perm())
	}

	if err := writeSingleMeta(context.Background(), fakeFFmpeg, audio, "REPLAYGAIN_TRACK_GAIN", "-5.00 dB", tagger.NewPathGuard([]string{tmp}, nil)); err != nil {
		t.Fatalf("writeSingleMeta err: %v", err)
	}
	rawArgs, err = os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawArgs), "0:v?") || !strings.Contains(string(rawArgs), "-c:v") {
		t.Fatalf("writeSingleMeta missing cover-art stream preservation flags:\n%s", string(rawArgs))
	}
	info, err = os.Stat(audio)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("writeSingleMeta mode = %o, want 0640", info.Mode().Perm())
	}
}

func TestAssessLosslessTranscodeAndContainerHeaders(t *testing.T) {
	// 1. Obvious 128kbps-to-FLAC spectral cliff (strong 10-15kHz energy, dead >16.5kHz) must reject.
	transcoded := StreamProbe{
		HasAudioStream: true,
		Codec:          "flac",
		Channels:       2,
		SampleRate:     44100,
		DurationMS:     180000,
		BitrateKbps:    650,
		HasSpectral:    true,
		SpectralLowDB:  -18,
		SpectralMidDB:  -32,
		SpectralHighDB: -88,
	}
	if err := AssessLosslessTranscode(transcoded, 14_000_000, "track.flac", "Song"); !errors.Is(err, ErrFakeLossless) {
		t.Fatalf("expected ErrFakeLossless on brickwall spectral shelf, got %v", err)
	}

	// 2. Implausibly low stereo 44.1kHz effective bitrate on loud track rejects.
	lowStereo := StreamProbe{
		HasAudioStream:       true,
		Codec:                "flac",
		Channels:             2,
		SampleRate:           44100,
		DurationMS:           180000,
		EffectiveBitrateKbps: 96,
		HasSpectral:          true,
		SpectralLowDB:        -20,
		SpectralMidDB:        -35,
		SpectralHighDB:       -45,
	}
	if err := AssessLosslessTranscode(lowStereo, 2_160_000, "low.flac", "Loud Track"); !errors.Is(err, ErrFakeLossless) {
		t.Fatalf("expected ErrFakeLossless on implausibly low stereo bitrate, got %v", err)
	}

	// 3. Quiet acoustic / vintage lo-fi / broadband true lossless must pass cleanly.
	quietAcoustic := StreamProbe{
		HasAudioStream:       true,
		Codec:                "flac",
		Channels:             2,
		SampleRate:           44100,
		DurationMS:           180000,
		EffectiveBitrateKbps: 110,
		HasSpectral:          true,
		SpectralLowDB:        -50,
		SpectralMidDB:        -68,
		SpectralHighDB:       -85,
	}
	if err := AssessLosslessTranscode(quietAcoustic, 2_400_000, "quiet.flac", "Acoustic Piece"); err != nil {
		t.Fatalf("quiet acoustic track falsely rejected: %v", err)
	}
	monoVintage := StreamProbe{
		HasAudioStream:       true,
		Codec:                "wav",
		Channels:             1,
		SampleRate:           44100,
		DurationMS:           180000,
		EffectiveBitrateKbps: 705,
		HasSpectral:          true,
		SpectralLowDB:        -22,
		SpectralMidDB:        -58,
		SpectralHighDB:       -82,
	}
	if err := AssessLosslessTranscode(monoVintage, 15_000_000, "mono.wav", "1964 Mono"); err != nil {
		t.Fatalf("mono vintage track falsely rejected: %v", err)
	}
	broadbandLossless := StreamProbe{
		HasAudioStream: true,
		Codec:          "flac",
		Channels:       2,
		SampleRate:     44100,
		DurationMS:     180000,
		BitrateKbps:    950,
		HasSpectral:    true,
		SpectralLowDB:  -16,
		SpectralMidDB:  -28,
		SpectralHighDB: -46,
	}
	if err := AssessLosslessTranscode(broadbandLossless, 21_000_000, "real.flac", "Real FLAC"); err != nil {
		t.Fatalf("true lossless track falsely rejected: %v", err)
	}

	// 4. Container magic checks support AIFF and WavPack.
	tmp := t.TempDir()
	aiff := filepath.Join(tmp, "ok.aiff")
	wv := filepath.Join(tmp, "ok.wv")
	badAiff := filepath.Join(tmp, "bad.aiff")
	_ = os.WriteFile(aiff, []byte("FORM\x00\x00\x00\x00AIFF"), 0o644)
	_ = os.WriteFile(wv, []byte("wvpk\x00\x00\x00\x00"), 0o644)
	_ = os.WriteFile(badAiff, []byte("RIFF\x00\x00\x00\x00WAVE"), 0o644)
	if err := checkMagicHeader(aiff); err != nil {
		t.Fatalf("valid AIFF rejected: %v", err)
	}
	if err := checkMagicHeader(wv); err != nil {
		t.Fatalf("valid WavPack rejected: %v", err)
	}
	if err := checkMagicHeader(badAiff); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("expected mismatched AIFF header error, got %v", err)
	}
}

func TestPathGuardRejectsReadOnlyQuarantineAndCacheSweep(t *testing.T) {
	rw := t.TempDir()
	ro := t.TempDir()
	guard := tagger.NewPathGuard([]string{rw}, []string{ro})

	roFile := filepath.Join(ro, "keep.flac")
	if err := os.WriteFile(roFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := QuarantineArtifactGuarded(roFile, filepath.Join(rw, "q"), guard); !errors.Is(err, tagger.ErrReadOnlyPath) {
		t.Fatalf("expected ErrReadOnlyPath for QuarantineArtifactGuarded on ro source, got %v", err)
	}
	if _, err := os.Stat(roFile); err != nil {
		t.Fatalf("expected ro file untouched: %v", err)
	}
	if removed := sweepCacheDirByAgeAndBytes(time.Now().Add(48*time.Hour), ro, time.Hour, 1, guard); removed != 0 {
		t.Fatalf("expected 0 removed from read-only dir, got %d", removed)
	}
	if _, err := os.Stat(roFile); err != nil {
		t.Fatalf("expected ro file untouched after cache sweep: %v", err)
	}
}
