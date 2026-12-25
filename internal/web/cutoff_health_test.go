// Package web tests for Chunk 5 cutoff lock toggle and health diagnostics view.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type stubChunk5Backend struct {
	*fakeWebBackend
	nopExtendedServices
	locked bool
}

func (s *stubChunk5Backend) ToggleTrackCutoffLock(_ context.Context, _ int64) (bool, error) {
	s.locked = !s.locked
	return s.locked, nil
}

func (s *stubChunk5Backend) PruneDisallowedWanted(context.Context) (int, error) { return 0, nil }
func (s *stubChunk5Backend) ResetLegacyCustomArtistsToDefault(context.Context, bool) (int, error) {
	return 0, nil
}

func (s *stubChunk5Backend) ToggleTrackIgnoreMBMatching(_ context.Context, _ int64) (bool, error) {
	return false, nil
}

func (s *stubChunk5Backend) ToggleLocalAlbumIgnoreMBMatching(_ context.Context, _ domain.AlbumRef) (bool, error) {
	return false, nil
}

func (s *stubChunk5Backend) BatchAlbumAction(_ context.Context, _ []domain.AlbumRef, _ string) (int, error) {
	return 0, nil
}

func (s *stubChunk5Backend) BatchTrackAction(_ context.Context, _ []int64, _ string, _ BatchTrackPatch) (int, error) {
	return 0, nil
}
func (s *stubChunk5Backend) DeleteTrack(_ context.Context, _ int64) error { return nil }
func (s *stubChunk5Backend) ExportMultiM3U(_ context.Context, _ []int64, _ []domain.AlbumRef) (string, error) {
	return "", nil
}

func (s *stubChunk5Backend) MergePreview(_ context.Context, _ []int64, _ string) (MergePreview, error) {
	return MergePreview{}, nil
}

func (s *stubChunk5Backend) MergeAlbumsEx(_ context.Context, _ []domain.AlbumRef, _, _, _ string, _ bool) (int, error) {
	return 0, nil
}

func (s *stubChunk5Backend) InspectTrack(_ context.Context, _ int64) (FileInspectInfo, error) {
	return FileInspectInfo{}, nil
}
func (s *stubChunk5Backend) UnmatchAlbum(_ context.Context, _ string) (int, error) { return 0, nil }
func (s *stubChunk5Backend) SplitTracksToAlbum(_ context.Context, _ []int64, _, _ string) (int, error) {
	return 0, nil
}

func (s *stubChunk5Backend) GetLibraryHealth(_ context.Context) (LibraryHealthView, error) {
	return LibraryHealthView{
		Diagnostics: HealthDiagnostics{
			Binaries: []BinaryVersionInfo{
				{Name: "ffmpeg", Path: "/usr/bin/ffmpeg", Version: "ffmpeg version 7.0", Available: true},
			},
			DiskVolumes: []DiskVolumeInfo{
				{Label: "Music Root", Path: "/music", FreeBytes: 1024 * 1024 * 1024, TotalBytes: 2048 * 1024 * 1024},
			},
			StaleJobs: 2,
		},
	}, nil
}

func (s *stubChunk5Backend) GetLibraryHealthTab(ctx context.Context, _ string, _, _ int) (LibraryHealthView, error) {
	return s.GetLibraryHealth(ctx)
}

func TestCutoffLockAndHealthDiagnostics(t *testing.T) {
	t.Parallel()
	b := &stubChunk5Backend{fakeWebBackend: &fakeWebBackend{}}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/7/toggle-cutoff-lock", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !b.locked {
		t.Fatalf("expected 303 and locked=true, got code=%d locked=%v", rec.Code, b.locked)
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /maintenance/health, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "ffmpeg version 7.0") || !strings.Contains(body, "Stale Jobs") {
		t.Fatalf("expected diagnostics rendered in health page")
	}
}
