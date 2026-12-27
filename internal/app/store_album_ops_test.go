package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestValidateAlbumMatchTargetFailFast(t *testing.T) {
	dir := t.TempDir()
	rwDir := filepath.Join(dir, "rw")
	roDir := filepath.Join(dir, "ro")
	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})
	b := &StoreBackend{guard: guard, cat: newCatalogCache()}

	const validMBID = "11111111-1111-1111-1111-111111111111"

	if _, err := b.validateAlbumMatchTarget([]string{filepath.Join(rwDir, "a.flac")}, "not-an-mbid"); err == nil {
		t.Fatal("expected error for invalid target MBID")
	}
	if _, err := b.validateAlbumMatchTarget(nil, validMBID); err == nil {
		t.Fatal("expected error for empty paths")
	}
	if _, err := b.validateAlbumMatchTarget([]string{filepath.Join(roDir, "a.flac")}, validMBID); !errors.Is(err, tagger.ErrReadOnlyPath) {
		t.Fatalf("expected ErrReadOnlyPath for read-only album, got %v", err)
	}
	got, err := b.validateAlbumMatchTarget([]string{filepath.Join(roDir, "a.flac"), filepath.Join(rwDir, "b.flac")}, validMBID)
	if err != nil || got != validMBID {
		t.Fatalf("expected valid writable target %q, got %q err=%v", validMBID, got, err)
	}
}

func TestGetReleaseDetailSurfacesSyncingAndSyncError(t *testing.T) {
	const mbid = "22222222-2222-2222-2222-222222222222"
	b := &StoreBackend{cat: newCatalogCache()}
	b.cat.setRelSyncRunning(mbid, true)

	detail, err := b.GetReleaseDetail(context.Background(), mbid)
	if err != nil {
		t.Fatalf("GetReleaseDetail err: %v", err)
	}
	if !detail.Syncing {
		t.Fatal("expected Detail.Syncing=true while relSyncRunning is active")
	}

	b.cat.setRelSyncRunning(mbid, false)
	b.cat.setRelSyncErr(mbid, "tag write failed")
	detail2, err := b.GetReleaseDetail(context.Background(), mbid)
	if err != nil {
		t.Fatalf("GetReleaseDetail err: %v", err)
	}
	if detail2.Syncing {
		t.Fatal("expected Detail.Syncing=false after completion")
	}
	if detail2.SyncError != "tag write failed" {
		t.Fatalf("expected SyncError %q, got %q", "tag write failed", detail2.SyncError)
	}
	// Error is consumed once shown.
	detail3, _ := b.GetReleaseDetail(context.Background(), mbid)
	if detail3.SyncError != "" {
		t.Fatalf("expected SyncError cleared on second read, got %q", detail3.SyncError)
	}
}
