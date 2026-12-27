package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubAlbumTagBackend struct {
	tags   map[string]tagger.AudioTags
	failOn string
	writes []string
}

func (s *stubAlbumTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	return s.tags[path], nil
}

func (s *stubAlbumTagBackend) WriteTags(_ context.Context, path string, patch tagger.TagPatch) error {
	if s.failOn != "" && path == s.failOn {
		return errors.New("disk write failed")
	}
	s.writes = append(s.writes, path)
	cur := s.tags[path]
	if patch.Album != nil {
		cur.Album = *patch.Album
	}
	s.tags[path] = cur
	return nil
}

func TestUpdateAlbumTagsForPathsPreflightAndPartialReport(t *testing.T) {
	dir := t.TempDir()
	rwDir := filepath.Join(dir, "rw")
	roDir := filepath.Join(dir, "ro")
	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})

	pRW1 := filepath.Join(rwDir, "01.flac")
	pRW2 := filepath.Join(rwDir, "02.flac")
	pRO := filepath.Join(roDir, "03.flac")

	// All read-only -> preflight returns ErrReadOnlyPath without writing anything.
	tb := &stubAlbumTagBackend{tags: map[string]tagger.AudioTags{pRO: {Album: "Old"}}}
	b := &StoreBackend{guard: guard, tagBackend: tb}
	err := b.UpdateAlbumTagsForPaths(context.Background(), []string{pRO}, AlbumTagUpdate{Title: "New"})
	if !errors.Is(err, tagger.ErrReadOnlyPath) {
		t.Fatalf("expected ErrReadOnlyPath, got %v", err)
	}
	if len(tb.writes) != 0 {
		t.Fatalf("expected 0 writes on read-only preflight, got %v", tb.writes)
	}

	// Mixed writable + read-only -> writes writable, reports skipped read-only path.
	tb2 := &stubAlbumTagBackend{tags: map[string]tagger.AudioTags{pRW1: {Album: "Old"}, pRO: {Album: "Old"}}}
	b2 := &StoreBackend{guard: guard, tagBackend: tb2}
	err2 := b2.UpdateAlbumTagsForPaths(context.Background(), []string{pRW1, pRO}, AlbumTagUpdate{Title: "New"})
	if err2 == nil || !strings.Contains(err2.Error(), "skipped 1 read-only") {
		t.Fatalf("expected skipped read-only message, got %v", err2)
	}
	if len(tb2.writes) != 1 || tb2.writes[0] != pRW1 {
		t.Fatalf("expected only %s written, got %v", pRW1, tb2.writes)
	}

	// Partial write failure -> continues remaining writable files and reports partial count.
	tb3 := &stubAlbumTagBackend{
		tags:   map[string]tagger.AudioTags{pRW1: {Album: "Old"}, pRW2: {Album: "Old"}},
		failOn: pRW1,
	}
	b3 := &StoreBackend{guard: guard, tagBackend: tb3}
	err3 := b3.UpdateAlbumTagsForPaths(context.Background(), []string{pRW1, pRW2}, AlbumTagUpdate{Title: "New"})
	if err3 == nil || !strings.Contains(err3.Error(), "updated 1 of 2 writable") {
		t.Fatalf("expected partial write report, got %v", err3)
	}
	if len(tb3.writes) != 1 || tb3.writes[0] != pRW2 {
		t.Fatalf("expected %s to still be written, got %v", pRW2, tb3.writes)
	}
}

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
