package worker

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureStagedCopyPreservesDownloadSource(t *testing.T) {
	tmp := t.TempDir()
	downloadsRoot := filepath.Join(tmp, "downloads")
	stagingRoot := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(downloadsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(downloadsRoot, "01 - Track.flac")
	if err := os.WriteFile(src, []byte("fLaCtestpayload"), 0o444); err != nil {
		t.Fatal(err)
	}

	w := &Worker{cfg: Config{MusicRoot: t.TempDir(), StagingRoot: stagingRoot}}
	staged, copied, err := w.ensureStagedCopy(src)
	if err != nil {
		t.Fatalf("ensureStagedCopy err: %v", err)
	}
	if !copied {
		t.Fatalf("expected file outside StagingRoot to be copied")
	}
	if filepath.Dir(staged) != filepath.Join(stagingRoot, "slskd-stage") {
		t.Fatalf("unexpected staged dir: %s", staged)
	}
	data, err := os.ReadFile(staged)
	if err != nil || string(data) != "fLaCtestpayload" {
		t.Fatalf("staged content mismatch: %q err=%v", string(data), err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("expected original download source preserved: %v", err)
	}

	// Already inside StagingRoot should not be copied again.
	already, copied2, err := w.ensureStagedCopy(staged)
	if err != nil || copied2 || already != staged {
		t.Fatalf("expected no-op for path inside StagingRoot, got path=%q copied=%v err=%v", already, copied2, err)
	}

	// Missing/lost staged source file should return os.ErrNotExist.
	missing := filepath.Join(downloadsRoot, "Artist", "Album", "missing.flac")
	if _, _, err := w.ensureStagedCopy(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for missing source, got %v", err)
	}
}

func TestAcquisitionAndStagingRefusedWithoutWritableLibraryRoot(t *testing.T) {
	tmp := t.TempDir()
	downloadsRoot := filepath.Join(tmp, "downloads")
	stagingRoot := filepath.Join(tmp, "staging")
	roRoot := filepath.Join(tmp, "ro-music")
	missingMusicRoot := filepath.Join(tmp, "missing-music")
	for _, d := range []string{downloadsRoot, stagingRoot, roRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(downloadsRoot, "01 - Track.flac")
	if err := os.WriteFile(src, []byte("fLaCtestpayload"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: music_root is missing/unmounted.
	wMissing := &Worker{cfg: Config{MusicRoot: missingMusicRoot, StagingRoot: stagingRoot}}
	if _, _, err := wMissing.ensureStagedCopy(src); !errors.Is(err, ErrRootsNotWritable) {
		t.Fatalf("expected ErrRootsNotWritable when music_root missing, got %v", err)
	}
	if err := wMissing.handleReleaseAcquire(t.Context(), ReleaseAcquirePayload{WantedID: 1}); !errors.Is(err, ErrRootsNotWritable) {
		t.Fatalf("expected handleReleaseAcquire ErrRootsNotWritable, got %v", err)
	}
	if err := wMissing.handleRecordingAcquire(t.Context(), RecordingAcquirePayload{WantedID: 2}); !errors.Is(err, ErrRootsNotWritable) {
		t.Fatalf("expected handleRecordingAcquire ErrRootsNotWritable, got %v", err)
	}

	// Case 2: only read-only roots exist (music_root empty).
	wRO := &Worker{cfg: Config{StagingRoot: stagingRoot, ReadOnlyRoots: []string{roRoot}}}
	if _, _, err := wRO.ensureStagedCopy(src); !errors.Is(err, ErrRootsNotWritable) {
		t.Fatalf("expected ErrRootsNotWritable when only RO roots exist, got %v", err)
	}

	// Verify nothing was staged in stagingRoot.
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected stagingRoot to stay empty, got %d entries", len(entries))
	}
}
