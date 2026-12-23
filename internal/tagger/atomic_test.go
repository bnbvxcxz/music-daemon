package tagger

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAtomicWriteFileAndExclusive(t *testing.T) {
	ctx := context.Background()
	rw := t.TempDir()
	ro := t.TempDir()
	guard := NewPathGuard([]string{rw}, []string{ro})

	target := filepath.Join(rw, "sub", "cover.jpg")
	if err := AtomicWriteFile(ctx, target, []byte("first"), 0o644, guard); err != nil {
		t.Fatalf("AtomicWriteFile failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "first" {
		t.Fatalf("got %q err=%v, want first", string(got), err)
	}

	wrote, err := AtomicWriteFileExclusive(ctx, target, []byte("second"), 0o644, guard)
	if err != nil || wrote {
		t.Fatalf("expected wrote=false, err=nil for existing file, got wrote=%v err=%v", wrote, err)
	}
	got, _ = os.ReadFile(target)
	if string(got) != "first" {
		t.Fatalf("exclusive write overwrote existing file: %q", string(got))
	}

	roTarget := filepath.Join(ro, "cover.jpg")
	if err := AtomicWriteFile(ctx, roTarget, []byte("nope"), 0o644, guard); err == nil {
		t.Fatalf("expected error writing inside read-only root")
	}
}

func TestTwoStepRenameAndOrphanCleanup(t *testing.T) {
	ctx := context.Background()
	rw := t.TempDir()
	guard := NewPathGuard([]string{rw}, nil)

	srcDir := filepath.Join(rw, "advantage Lucy")
	dstDir := filepath.Join(rw, "Advantage Lucy")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	trackPath := filepath.Join(srcDir, "01.flac")
	if err := AtomicWriteFile(ctx, trackPath, []byte("fLaC"), 0o644, guard); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if err := TwoStepRename(ctx, srcDir, dstDir, guard); err != nil {
		t.Fatalf("TwoStepRename failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "01.flac")); err != nil {
		t.Fatalf("expected renamed dir contents at dst: %v", err)
	}
	entries, _ := os.ReadDir(rw)
	for _, ent := range entries {
		if filepath.Ext(ent.Name()) == tempIntentSuffix {
			t.Fatalf("stray intent file left behind: %s", ent.Name())
		}
	}

	// Simulate crash mid-TwoStepRename + stale write temp file.
	interruptedStage := filepath.Join(rw, tempMovePrefix+"999")
	interruptedDst := filepath.Join(rw, "Recovered Artist")
	if err := os.MkdirAll(interruptedStage, 0o755); err != nil {
		t.Fatalf("mkdir interrupted stage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(interruptedStage, "track.flac"), []byte("fLaC"), 0o644); err != nil {
		t.Fatalf("write interrupted payload: %v", err)
	}
	intentFile := interruptedStage + tempIntentSuffix
	if err := os.WriteFile(intentFile, []byte(interruptedDst+"\n"), 0o644); err != nil {
		t.Fatalf("write intent file: %v", err)
	}
	staleTmp := filepath.Join(rw, tempWritePrefix+"stale")
	if err := os.WriteFile(staleTmp, []byte("partial"), 0o644); err != nil {
		t.Fatalf("write stale tmp: %v", err)
	}
	oldTime := time.Now().Add(-1 * time.Hour)
	_ = os.Chtimes(staleTmp, oldTime, oldTime)

	cleaned, err := CleanupOrphanedTempFiles(ctx, rw, 10*time.Minute, guard)
	if err != nil {
		t.Fatalf("CleanupOrphanedTempFiles failed: %v", err)
	}
	if cleaned < 2 {
		t.Fatalf("expected >= 2 cleaned/reconciled artifacts, got %d", cleaned)
	}
	if _, err := os.Stat(filepath.Join(interruptedDst, "track.flac")); err != nil {
		t.Fatalf("expected interrupted move to reconcile cleanly to %s: %v", interruptedDst, err)
	}
	if _, err := os.Stat(staleTmp); !os.IsNotExist(err) {
		t.Fatalf("expected stale write tmp file removed")
	}
}

func TestCreateTempFileSuffix(t *testing.T) {
	dir := t.TempDir()
	f, err := CreateTempFile(dir, ".md-test-")
	if err != nil {
		t.Fatalf("CreateTempFile: %v", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	if filepath.Ext(name) != ".tmp" {
		t.Fatalf("expected .tmp suffix, got %q", name)
	}
}
