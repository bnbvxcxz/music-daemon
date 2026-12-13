// Package worker tests for CUE sheet parsing.
package worker

import (
	"os"
	"path/filepath"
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
