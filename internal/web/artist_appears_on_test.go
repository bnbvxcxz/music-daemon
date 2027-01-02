package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type appearsOnArtistBackend struct {
	*fakeWebBackend
	detail ArtistDetailView
}

func (b *appearsOnArtistBackend) GetArtistDetail(context.Context, string) (ArtistDetailView, error) {
	return b.detail, nil
}

func (b *appearsOnArtistBackend) GetLocalArtistDetail(context.Context, string, bool) (ArtistDetailView, error) {
	return b.detail, nil
}

func TestAppearsOnCardLinksToPrimaryArtistNotCurrentPage(t *testing.T) {
	currentMBID := "11111111-1111-4111-8111-111111111111"
	primaryMBID := "22222222-2222-4222-8222-222222222222"

	t.Run("matched artist page with Appears On release having distinct primary MBID", func(t *testing.T) {
		be := &appearsOnArtistBackend{
			fakeWebBackend: &fakeWebBackend{},
			detail: ArtistDetailView{
				Artist: ArtistRow{Name: "Madlib", MBID: currentMBID},
				LocalAppearsOn: []LibraryAlbumRow{
					{
						Title:        "Piñata",
						AlbumArtist:  "Freddie Gibbs & Madlib",
						ArtistMBID:   primaryMBID,
						ReleaseMBID:  "33333333-3333-4333-8333-333333333333",
						DetailURL:    "/releases/mbz/33333333-3333-4333-8333-333333333333",
						TrackCount:   17,
						FirstTrackID: 1,
					},
				},
			},
		}
		srv, err := NewServer(be, nil)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+currentMBID+"?tab=library", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := rec.Body.String()
		wantLink := `href="/artists/mbz/` + primaryMBID + `" data-ctx-type="artist" data-ctx-artist="Freddie Gibbs"`
		if !strings.Contains(body, wantLink) {
			t.Fatalf("expected primary artist link %q on Appears On card", wantLink)
		}
		wrongLink := `href="/artists/mbz/` + currentMBID + `" data-ctx-type="artist" data-ctx-artist="Freddie Gibbs"`
		if strings.Contains(body, wrongLink) {
			t.Fatalf("Appears On card wrongly linked Freddie Gibbs to current artist page MBID %s", currentMBID)
		}
	})

	t.Run("matched artist page with Appears On release lacking primary MBID links to local artist page", func(t *testing.T) {
		be := &appearsOnArtistBackend{
			fakeWebBackend: &fakeWebBackend{},
			detail: ArtistDetailView{
				Artist: ArtistRow{Name: "Madlib", MBID: currentMBID},
				LocalAppearsOn: []LibraryAlbumRow{
					{
						Title:        "Bandana",
						AlbumArtist:  "Freddie Gibbs",
						ArtistMBID:   "",
						DetailURL:    "/albums/local/42",
						TrackCount:   15,
						FirstTrackID: 42,
					},
				},
			},
		}
		srv, err := NewServer(be, nil)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+currentMBID+"?tab=library", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `href="/artists/local?name=Freddie+Gibbs"`) && !strings.Contains(body, `href="/artists/local?name=Freddie&#43;Gibbs"`) {
			t.Fatalf("expected local primary artist link for Freddie Gibbs on Appears On card")
		}
		wrongLink := `href="/artists/mbz/` + currentMBID + `" data-ctx-type="artist" data-ctx-artist="Freddie Gibbs"`
		if strings.Contains(body, wrongLink) {
			t.Fatalf("Appears On card wrongly inherited current artist page MBID %s", currentMBID)
		}
	})
}
