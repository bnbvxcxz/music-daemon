package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScannerIgnoresHygieneTempAndDotfiles(t *testing.T) {
	root := t.TempDir()
	albumDir := filepath.Join(root, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	normal := filepath.Join(albumDir, "01 - Track.flac")
	hygieneTmp := filepath.Join(albumDir, ".music-daemon-hygiene-12345.flac")
	appleDouble := filepath.Join(albumDir, "._01 - Track.flac")
	for _, p := range []string{normal, hygieneTmp, appleDouble} {
		if err := os.WriteFile(p, []byte("not-audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sc := New(RootConfig{WritableRoots: []string{root}}, nil)
	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(res.Tracks) != 1 || res.Tracks[0].Path != normal {
		t.Fatalf("expected only %s to be scanned, got %+v", normal, res.Tracks)
	}
}
