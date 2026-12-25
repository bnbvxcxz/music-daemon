// Package worker tests for CUE sheet parsing.
package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCueSheet(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cuePath := filepath.Join(dir, "album.cue")
	content := `PERFORMER "Artist"
TITLE "Album"
FILE "album.flac" WAVE
  TRACK 01 AUDIO
    TITLE "Intro"
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    TITLE "Main"
    INDEX 01 03:15:00
`
	if err := os.WriteFile(cuePath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	tracks, err := ParseCueSheet(cuePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 2 {
		t.Fatalf("expected 2 tracks, got %d", len(tracks))
	}
	if tracks[0].StartSec != 0 || tracks[0].EndSec != 195 || tracks[1].StartSec != 195 {
		t.Fatalf("unexpected timestamps: %+v", tracks)
	}
}

func TestParseCueSheetValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Duplicate track numbers rejected.
	dupCue := filepath.Join(dir, "dup.cue")
	_ = os.WriteFile(dupCue, []byte("FILE \"a.flac\" WAVE\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n  TRACK 01 AUDIO\n    INDEX 01 01:00:00\n"), 0o644)
	if _, err := ParseCueSheet(dupCue); err == nil {
		t.Fatal("expected duplicate track number to fail")
	}

	// Track 00 rejected.
	zeroCue := filepath.Join(dir, "zero.cue")
	_ = os.WriteFile(zeroCue, []byte("FILE \"a.flac\" WAVE\n  TRACK 00 AUDIO\n    INDEX 01 00:00:00\n"), 0o644)
	if _, err := ParseCueSheet(zeroCue); err == nil {
		t.Fatal("expected track number 0 to fail")
	}

	// Oversized (>1 MiB) cue sheet rejected.
	bigCue := filepath.Join(dir, "big.cue")
	_ = os.WriteFile(bigCue, []byte(strings.Repeat("REM pad\n", 200000)), 0o644)
	if _, err := ParseCueSheet(bigCue); err == nil {
		t.Fatal("expected >1 MiB cue sheet to fail")
	}
}
