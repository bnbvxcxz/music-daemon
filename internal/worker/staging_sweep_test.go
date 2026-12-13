// Package worker tests for Chunk 5 orphaned staging cleanup sweep.
package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSweepOrphanedStagingRemovesOldTempDirs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	oldDir := filepath.Join(stagingRoot, "cue-split-old")
	freshDir := filepath.Join(stagingRoot, "ytdlp-fresh")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(oldDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	guard := &tagger.PathGuard{WritableRoots: []string{musicRoot, stagingRoot}}
	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, nil, nil, nil, nil, nil, guard, nil, nil, nil)
	removed := w.SweepOrphanedStaging(context.Background(), 24*time.Hour)
	if removed != 1 {
		t.Fatalf("expected 1 removed dir, got %d", removed)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed", oldDir)
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("expected fresh dir %s to remain: %v", freshDir, err)
	}
}
