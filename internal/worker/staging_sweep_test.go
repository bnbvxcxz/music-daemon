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

func TestRollbackBackupProtectedFromTempCleanup(t *testing.T) {
	t.Parallel()
	stagingRoot := t.TempDir()
	src := filepath.Join(t.TempDir(), "old.flac")
	if err := os.WriteFile(src, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	backupPath, err := backupFileForRollback(src, stagingRoot)
	if err != nil {
		t.Fatalf("backupFileForRollback: %v", err)
	}
	if filepath.Base(filepath.Dir(backupPath)) != ".rollback-recovery" {
		t.Fatalf("expected backup inside .rollback-recovery, got %s", backupPath)
	}
	if _, err := tagger.CleanupOrphanedTempFiles(context.Background(), stagingRoot, 0, nil); err != nil {
		t.Fatalf("CleanupOrphanedTempFiles: %v", err)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("expected rollback backup %s to survive temp cleanup: %v", backupPath, err)
	}
}
