package tagger

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOrganizeRealGeneratedAudioAndCoverFiles(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	roDir := filepath.Join(root, "ro")
	unsortedDir := filepath.Join(musicDir, "Unsorted")
	if err := os.MkdirAll(unsortedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srcFlac := filepath.Join(unsortedDir, "raw_track.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=523:sample_rate=44100", "-t", "0.3", srcFlac).CombinedOutput(); err != nil {
		t.Fatalf("generate flac: %v (%s)", err, out)
	}
	coverJpg := filepath.Join(unsortedDir, "cover.jpg")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "color=c=red:s=32x32", "-frames:v", "1", coverJpg).CombinedOutput(); err != nil {
		t.Fatalf("generate cover.jpg: %v (%s)", err, out)
	}
	roFlac := filepath.Join(roDir, "01.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2", roFlac).CombinedOutput(); err != nil {
		t.Fatalf("generate ro flac: %v (%s)", err, out)
	}

	guard := NewPathGuard([]string{musicDir}, []string{roDir})
	backend := &memoryBackend{
		tags: map[string]AudioTags{
			srcFlac: {
				AlbumArtist: "Real Band",
				Artist:      "Real Band",
				Album:       "Debut LP",
				DiscNumber:  1,
				TrackNumber: 1,
				Title:       "Opening",
			},
		},
	}

	plan, err := PlanOrganize(context.Background(), []string{musicDir, roDir}, DefaultPathRulesConfig(), backend, guard, func(p string) bool {
		return filepath.Ext(p) == ".flac"
	})
	if err != nil {
		t.Fatalf("PlanOrganize: %v", err)
	}

	moved, err := ExecuteOrganize(context.Background(), plan, guard)
	if err != nil {
		t.Fatalf("ExecuteOrganize: %v", err)
	}
	if moved != 1 {
		t.Fatalf("moved = %d, want 1", moved)
	}

	dstFlac := filepath.Join(musicDir, "Real Band", "Debut LP", "01 - Opening.flac")
	if _, err := os.Stat(dstFlac); err != nil {
		t.Fatalf("expected organized FLAC at %s: %v", dstFlac, err)
	}
	if out, err := exec.CommandContext(context.Background(), "ffprobe", "-v", "error", "-show_streams", dstFlac).CombinedOutput(); err != nil {
		t.Fatalf("ffprobe failed on organized real FLAC: %v (%s)", err, out)
	}

	// Verify MoveFile refuses read-only root while preserving real audio file.
	if err := MoveFile(context.Background(), dstFlac, filepath.Join(roDir, "blocked.flac"), guard); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("MoveFile into read-only root err = %v, want ErrReadOnlyPath", err)
	}
	// Verify ExecuteOrganize moved the orphan cover.jpg into the organized album dir.
	dstCover := filepath.Join(filepath.Dir(dstFlac), "cover.jpg")
	if _, err := os.Stat(dstCover); err != nil {
		t.Fatalf("expected ExecuteOrganize to move cover.jpg to %s: %v", dstCover, err)
	}
	// Verify MoveFile moves an additional real image atomically into the organized album dir.
	extraSrc := filepath.Join(musicDir, "extra.jpg")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "color=c=blue:s=32x32", "-frames:v", "1", extraSrc).CombinedOutput(); err != nil {
		t.Fatalf("generate extra.jpg: %v (%s)", err, out)
	}
	extraDst := filepath.Join(filepath.Dir(dstFlac), "extra.jpg")
	if err := MoveFile(context.Background(), extraSrc, extraDst, guard); err != nil {
		t.Fatalf("MoveFile extra.jpg: %v", err)
	}
	if _, err := os.Stat(extraDst); err != nil {
		t.Fatalf("expected moved extra.jpg at %s: %v", extraDst, err)
	}
}
