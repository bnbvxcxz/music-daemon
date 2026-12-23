package tagger

import (
	"errors"
	"testing"
)

func TestCheckMinFreeSpace(t *testing.T) {
	dir := t.TempDir()
	// Normal small threshold should pass.
	if err := CheckMinFreeSpace(dir, 1024); err != nil {
		t.Fatalf("expected 1 KiB check to pass on %s: %v", dir, err)
	}
	// Impossibly high threshold should return ErrInsufficientDiskSpace.
	err := CheckMinFreeSpace(dir, ^uint64(0))
	if !errors.Is(err, ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace, got %v", err)
	}
	// Zero threshold disables check.
	if err := CheckMinFreeSpace(dir, 0); err != nil {
		t.Fatalf("expected 0 threshold to pass, got %v", err)
	}
}
