package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type stubPaginationArtistBackend struct {
	*StoreBackend
	artists     []ArtistRow
	detail      ArtistDetailView
	deletedMBID string
	statsView   StatsView
}

func (b *stubPaginationArtistBackend) ListArtists(context.Context) ([]ArtistRow, error) {
	return b.artists, nil
}

func (b *stubPaginationArtistBackend) GetArtistDetail(context.Context, string) (ArtistDetailView, error) {
	return b.detail, nil
}

func (b *stubPaginationArtistBackend) DeleteArtist(_ context.Context, mbid string) error {
	b.deletedMBID = mbid
	return nil
}

func (b *stubPaginationArtistBackend) GetStats(context.Context, string) (StatsView, error) {
	return b.statsView, nil
}

func TestPaginateSlice(t *testing.T) {
	items := make([]int, 105)
	for i := range items {
		items[i] = i + 1
	}
	page2, meta := PaginateSlice(items, 2, 50, 48)
	if len(page2) != 50 || page2[0] != 51 || page2[49] != 100 {
		t.Fatalf("unexpected page2: len=%d first=%d", len(page2), page2[0])
	}
	if meta.Page != 2 || meta.TotalPages != 3 || !meta.HasPrev || !meta.HasNext || meta.PrevPage != 1 || meta.NextPage != 3 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	page3, meta3 := PaginateSlice(items, 99, 50, 48)
	if len(page3) != 5 || meta3.Page != 3 || meta3.HasNext {
		t.Fatalf("unexpected clamped page3: len=%d meta=%+v", len(page3), meta3)
	}
}

func TestArtistsPaginationFilterAndDelete(t *testing.T) {
	var artists []ArtistRow
	for i := 1; i <= 55; i++ {
		artists = append(artists, ArtistRow{
			MBID: fmt.Sprintf("11111111-1111-4111-8111-%012d", i),
			Name: fmt.Sprintf("Artist %02d", i),
		})
	}
	mbid := "11111111-1111-4111-8111-000000000001"
	be := &stubPaginationArtistBackend{
		StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil),
		artists:      artists,
		detail: ArtistDetailView{
			Artist: ArtistRow{MBID: mbid, Name: "Boris"},
			Albums: []DiscographyCard{
				{ReleaseGroup: domain.ReleaseGroup{MBID: "a1", Title: "Owned Album", Monitored: true}, StatusLabel: "Owned", OwnedTracks: 10},
				{ReleaseGroup: domain.ReleaseGroup{MBID: "a2", Title: "Missing Unmonitored", Monitored: false}, StatusLabel: "Missing", OwnedTracks: 0},
			},
		},
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Artists page 2
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists?page=2&limit=25", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /artists?page=2 status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Page 2 of 3 (55 artists)") || !strings.Contains(body, "Artist 26") || strings.Contains(body, "Artist 01") {
		t.Fatalf("artists pagination mismatch")
	}

	// Artist detail filter=owned
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+mbid+"?filter=owned", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /artists/{mbid}?filter=owned status = %d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "Owned Album") || strings.Contains(body, "Missing Unmonitored") {
		t.Fatalf("artist detail owned filter failed")
	}

	// Unconfirmed delete artist must be rejected server-side
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/"+mbid+"/delete", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || be.deletedMBID != "" {
		t.Fatalf("unconfirmed POST /artists/{mbid}/delete status=%d deleted=%q, want 400 and empty", rec.Code, be.deletedMBID)
	}

	// Confirmed step-2 delete artist
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/"+mbid+"/delete", strings.NewReader("confirm_delete=1&confirm_step=2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.deletedMBID != mbid {
		t.Fatalf("POST /artists/{mbid}/delete status=%d deleted=%q", rec.Code, be.deletedMBID)
	}
}

func TestStatsPagination(t *testing.T) {
	tracks := make([]TrackRow, 60)
	for i := range tracks {
		tracks[i] = TrackRow{ID: int64(i + 1), Title: fmt.Sprintf("StatTrack-%02d", i+1)}
	}
	be := &stubPaginationArtistBackend{
		StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil),
		statsView:    StatsView{Tracks: tracks},
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stats?page=2&limit=50", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /stats?page=2 status = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/library?tab=overview" {
		t.Fatalf("GET /stats?page=2 Location = %q, want /library?tab=overview", loc)
	}
}
