package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestAlbumDownloadZIP(t *testing.T) {
	root := t.TempDir()
	rwRoot := filepath.Join(root, "music")
	roRoot := filepath.Join(root, "ro-ost")
	outsideRoot := filepath.Join(root, "outside")
	for _, d := range []string{rwRoot, roRoot, outsideRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	rwTrack := filepath.Join(rwRoot, "01 - Opening.flac")
	roTrack := filepath.Join(roRoot, "02 - Ending.flac")
	outsideTrack := filepath.Join(outsideRoot, "03 - Secret.flac")
	nonAudio := filepath.Join(rwRoot, "cover.jpg")
	for path, data := range map[string]string{
		rwTrack:      "flac-one",
		roTrack:      "flac-two",
		outsideTrack: "should-not-leak",
		nonAudio:     "not-audio",
	} {
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	guard := tagger.NewPathGuard([]string{rwRoot}, []string{roRoot})
	baseBe := &smokeBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		localAlbums: map[int64]ReleaseDetailView{
			10: {
				LocalAlbum:   true,
				FirstTrackID: 10,
				TotalDiscs:   1,
				Release: domain.Release{
					Title:        "Test: Album/Vol.1",
					ArtistCredit: "Test Artist",
				},
				Tracks: []TrackRow{
					{ID: 10, Path: rwTrack, DiscNumber: 1, TrackNumber: 1, Title: "Opening"},
					{ID: 11, Path: roTrack, DiscNumber: 1, TrackNumber: 2, Title: "Ending", ReadOnly: true},
					{ID: 12, Path: outsideTrack, DiscNumber: 1, TrackNumber: 3, Title: "Secret"},
					{ID: 13, Path: nonAudio, DiscNumber: 1, TrackNumber: 4, Title: "Cover"},
				},
			},
			99: {
				LocalAlbum:   true,
				FirstTrackID: 99,
				Release:      domain.Release{Title: "Blocked", ArtistCredit: "Nobody"},
				Tracks: []TrackRow{
					{ID: 99, Path: outsideTrack, DiscNumber: 1, TrackNumber: 1, Title: "Secret"},
				},
			},
		},
	}
	be := &zipTrackStreamBackend{smokeBackend: baseBe}

	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Local album page renders Download ZIP link with hx-boost="false".
	pageRec := httptest.NewRecorder()
	h.ServeHTTP(pageRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/10", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /albums/local/10 = %d", pageRec.Code)
	}
	body := pageRec.Body.String()
	if !strings.Contains(body, `href="/export/album.zip?album_id=10"`) || !strings.Contains(body, "Download ZIP") {
		t.Fatalf("expected Download ZIP link in release_detail page")
	}

	// 2. GET /export/album.zip?album_id=10 streams ZIP containing rw + ro audio files, excluding outside & non-audio, without gzip wrapping.
	zipReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/export/album.zip?album_id=10", nil)
	zipReq.Header.Set("Accept-Encoding", "gzip")
	zipRec := httptest.NewRecorder()
	h.ServeHTTP(zipRec, zipReq)
	if zipRec.Code != http.StatusOK {
		t.Fatalf("GET /export/album.zip?album_id=10 = %d: %s", zipRec.Code, zipRec.Body.String())
	}
	if ce := zipRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no Content-Encoding on album.zip, got %q", ce)
	}
	if ct := zipRec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected Content-Type application/zip, got %q", ct)
	}
	if cd := zipRec.Header().Get("Content-Disposition"); cd != `attachment; filename="Test Artist - Test_ Album_Vol.1.zip"` {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipRec.Body.Bytes()), int64(zipRec.Body.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	got := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, oErr := f.Open()
		if oErr != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, oErr)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		got[f.Name] = string(b)
	}
	if len(got) != 2 || got["01 - Opening.flac"] != "flac-one" || got["02 - Ending.flac"] != "flac-two" {
		t.Fatalf("unexpected zip entries: %#v", got)
	}

	// 3. Album with only outside-root files returns 404.
	blockedRec := httptest.NewRecorder()
	h.ServeHTTP(blockedRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/export/album.zip?album_id=99", nil))
	if blockedRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for outside-root album, got %d", blockedRec.Code)
	}

	// 4. Missing/invalid album_id returns 400.
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/export/album.zip?album_id=abc", nil))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid album_id, got %d", badRec.Code)
	}

	// 5. GET /export/track/10 downloads a single track with attachment disposition.
	trReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/export/track/10", nil)
	trReq.Header.Set("Accept-Encoding", "gzip")
	trRec := httptest.NewRecorder()
	h.ServeHTTP(trRec, trReq)
	if trRec.Code != http.StatusOK {
		t.Fatalf("GET /export/track/10 = %d: %s", trRec.Code, trRec.Body.String())
	}
	if cd := trRec.Header().Get("Content-Disposition"); cd != `attachment; filename="01 - Opening.flac"` {
		t.Fatalf("unexpected track Content-Disposition: %q", cd)
	}
	if trRec.Body.String() != "flac-one" {
		t.Fatalf("unexpected track body: %q", trRec.Body.String())
	}
}

type zipTrackStreamBackend struct {
	*smokeBackend
}

func (b *zipTrackStreamBackend) TrackStreamPath(_ context.Context, id int64) (string, DownloaderConfig, string, error) {
	for _, alb := range b.localAlbums {
		for _, tr := range alb.Tracks {
			if tr.ID == id {
				return tr.Path, DownloaderConfig{}, tr.Title, nil
			}
		}
	}
	return "", DownloaderConfig{}, "", nil
}
