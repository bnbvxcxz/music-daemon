package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"
)

func TestParseCueSheetMultiFilePreGapAndShiftJIS(t *testing.T) {
	utf8Cue := `FILE "disc1_a.flac" WAVE
  TRACK 01 AUDIO
    TITLE "夜明け"
    PERFORMER "テスト"
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    TITLE "真昼"
    INDEX 00 03:58:00
    INDEX 01 04:00:00
FILE "disc1_b.flac" WAVE
  TRACK 03 AUDIO
    TITLE "黄昏"
    INDEX 01 00:00:00
`
	sjisBytes, _, err := transform.Bytes(japanese.ShiftJIS.NewEncoder(), []byte(utf8Cue))
	if err != nil {
		t.Fatalf("encode shift-jis: %v", err)
	}
	if bytes.Equal(sjisBytes, []byte(utf8Cue)) {
		t.Fatal("expected non-UTF8 Shift-JIS bytes")
	}

	p := filepath.Join(t.TempDir(), "album.cue")
	if err := os.WriteFile(p, sjisBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	tracks, err := ParseCueSheet(p)
	if err != nil {
		t.Fatalf("ParseCueSheet: %v", err)
	}
	if len(tracks) != 3 {
		t.Fatalf("len(tracks) = %d, want 3", len(tracks))
	}
	if tracks[0].Title != "夜明け" || tracks[0].File != "disc1_a.flac" {
		t.Fatalf("track 1 = %+v", tracks[0])
	}
	// Track 1 EndSec should stop at Track 2 INDEX 00 pre-gap (238.0s), not INDEX 01 (240.0s).
	if tracks[0].EndSec != 238.0 {
		t.Fatalf("track 1 EndSec = %v, want 238.0", tracks[0].EndSec)
	}
	// Track 2 is at end of disc1_a.flac; Track 3 is in disc1_b.flac, so EndSec must remain 0.
	if tracks[1].EndSec != 0 || tracks[2].File != "disc1_b.flac" {
		t.Fatalf("unexpected file boundary handling: t2=%+v t3=%+v", tracks[1], tracks[2])
	}
}

func TestFormatOpusR128GainAndArtistCheckCadence(t *testing.T) {
	// -18 LUFS reference: 0.00 dB RG -> -5.0 dB relative to -23 LUFS -> -1280 in Q7.8.
	if got, ok := formatOpusR128Gain("0.00 dB"); !ok || got != "-1280" {
		t.Fatalf("formatOpusR128Gain(0.00 dB) = (%q, %v), want (-1280, true)", got, ok)
	}
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if got := ArtistCheckCadence("2025-05-01", now); got != 24*time.Hour {
		t.Fatalf("active artist cadence = %v, want 24h", got)
	}
	if got := ArtistCheckCadence("2010-01-01", now); got != 7*24*time.Hour {
		t.Fatalf("legacy artist cadence = %v, want 168h", got)
	}
}
