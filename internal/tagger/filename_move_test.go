package tagger

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMoveFileRefusesOverwriteUnlessExplicit(t *testing.T) {
	root := t.TempDir()
	guard := &PathGuard{WritableRoots: []string{root}}

	src1 := filepath.Join(root, "src1.flac")
	src2 := filepath.Join(root, "src2.flac")
	dst := filepath.Join(root, "dst.flac")

	if err := os.WriteFile(src1, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := MoveFile(context.Background(), src1, dst, guard); err != nil {
		t.Fatalf("initial MoveFile failed: %v", err)
	}
	if err := MoveFile(context.Background(), src2, dst, guard); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected MoveFile to refuse overwrite with os.ErrExist, got %v", err)
	}
	if err := MoveFileOverwrite(context.Background(), src2, dst, guard); err != nil {
		t.Fatalf("MoveFileOverwrite failed: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "second" {
		t.Fatalf("expected overwritten content 'second', got %q (err=%v)", string(got), err)
	}
}

func TestParseAudioFilenameAndDisambiguatePath(t *testing.T) {
	trk, art, tit := ParseAudioFilename("03 - Aphex Twin - Xtal.flac")
	if trk != 3 || art != "Aphex Twin" || tit != "Xtal" {
		t.Fatalf("ParseAudioFilename got (%d, %q, %q)", trk, art, tit)
	}

	trk2, art2, tit2 := ParseAudioFilename("Burial - Archangel.mp3")
	if trk2 != 0 || art2 != "Burial" || tit2 != "Archangel" {
		t.Fatalf("ParseAudioFilename got (%d, %q, %q)", trk2, art2, tit2)
	}

	dir := t.TempDir()
	existing := filepath.Join(dir, "Archangel.mp3")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	next := DisambiguatePath(existing)
	if filepath.Base(next) != "Archangel (2).mp3" {
		t.Fatalf("expected Archangel (2).mp3, got %s", next)
	}
}
