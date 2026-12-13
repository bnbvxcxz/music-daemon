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

	w := &Worker{cfg: Config{StagingRoot: stagingRoot}}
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
