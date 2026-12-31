package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type canonicalReleaseTestBackend struct {
	*fakeWebBackend
	refs        map[int64]domain.AlbumRef
	localDetail map[int64]app.ReleaseDetailView
	relDetails  map[string]app.ReleaseDetailView
}

func (b *canonicalReleaseTestBackend) ResolveAlbumRef(_ context.Context, trackID int64) (domain.AlbumRef, error) {
	if ref, ok := b.refs[trackID]; ok {
		return ref, nil
	}
	return domain.NewTrackAlbumRef(trackID), nil
}

func (b *canonicalReleaseTestBackend) GetLocalAlbumDetail(_ context.Context, ref domain.AlbumRef) (app.ReleaseDetailView, error) {
	if d, ok := b.localDetail[ref.TrackID]; ok {
		return d, nil
	}
	return app.ReleaseDetailView{
		LocalAlbum:   true,
		FirstTrackID: ref.TrackID,
		Release:      domain.Release{Title: "Local Album", ArtistCredit: "Local Artist"},
	}, nil
}

func (b *canonicalReleaseTestBackend) GetReleaseDetail(_ context.Context, mbid string) (app.ReleaseDetailView, error) {
	if d, ok := b.relDetails[mbid]; ok {
		return d, nil
	}
	return app.ReleaseDetailView{
		Release: domain.Release{MBID: mbid, Title: "Remote Release"},
	}, nil
}

func TestCanonicalReleaseURL(t *testing.T) {
	const mbid = "11111111-1111-4111-8111-111111111111"
	cases := []struct {
		mbid    string
		trackID int64
		want    string
	}{
		{mbid, 42, "/releases/mbz/" + mbid},
		{strings.ToUpper(mbid), 0, "/releases/mbz/" + mbid},
		{"not-a-mbid", 42, "/albums/local/42"},
		{"", 99, "/albums/local/99"},
		{"", 0, "/library?tab=albums"},
	}
	for _, tc := range cases {
		if got := canonicalReleaseURL(tc.mbid, tc.trackID); got != tc.want {
			t.Errorf("canonicalReleaseURL(%q, %d) = %q, want %q", tc.mbid, tc.trackID, got, tc.want)
		}
	}
}

func TestCanonicalReleaseRedirects(t *testing.T) {
	const (
		relMBID = "22222222-2222-4222-8222-222222222222"
		artMBID = "33333333-3333-4333-8333-333333333333"
	)
	tmp := t.TempDir()
	b := &canonicalReleaseTestBackend{
		fakeWebBackend: &fakeWebBackend{guard: tagger.NewPathGuard([]string{tmp}, nil)},
		refs: map[int64]domain.AlbumRef{
			10: domain.NewReleaseAlbumRef(relMBID),
		},
		localDetail: map[int64]app.ReleaseDetailView{
			20: {
				LocalAlbum:   true,
				FirstTrackID: 20,
				Release:      domain.Release{MBID: relMBID, Title: "Matched Via Detail", ArtistCredit: "Perfume"},
			},
			30: {
				LocalAlbum:   true,
				FirstTrackID: 30,
				HasWritable:  true,
				Release:      domain.Release{Title: "Truly Unmatched", ArtistCredit: "Midori"},
			},
		},
		relDetails: map[string]app.ReleaseDetailView{
			relMBID: {
				FirstTrackID: 10,
				HasWritable:  true,
				Release: domain.Release{
					MBID:         relMBID,
					Title:        "GAME",
					ArtistCredit: "Perfume",
					ArtistMBIDs:  []string{artMBID},
				},
			},
		},
	}

	srv, err := NewServer(b, b.guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Matched via AlbumRef redirects 303 to /releases/mbz/{mbid} preserving query params.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/10?msg=updated", nil))
	if rec1.Code != http.StatusSeeOther || rec1.Header().Get("Location") != "/releases/mbz/"+relMBID+"?msg=updated" {
		t.Fatalf("GET /albums/local/10 = (%d, %q), want 303 /releases/mbz/%s?msg=updated", rec1.Code, rec1.Header().Get("Location"), relMBID)
	}

	// 2. Matched via detail.Release.MBID redirects 303 to /releases/mbz/{mbid}.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/20", nil))
	if rec2.Code != http.StatusSeeOther || rec2.Header().Get("Location") != "/releases/mbz/"+relMBID {
		t.Fatalf("GET /albums/local/20 = (%d, %q), want 303 /releases/mbz/%s", rec2.Code, rec2.Header().Get("Location"), relMBID)
	}

	// 3. Truly unmatched local album stays on /albums/local/30 without split toggle buttons or inline scripts.
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/30", nil))
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET /albums/local/30 = %d, want 200", rec3.Code)
	}
	body3 := rec3.Body.String()
	for _, forbidden := range []string{"Remote MBZ View", "Local View"} {
		if strings.Contains(body3, forbidden) {
			t.Fatalf("unmatched album page must not contain %q", forbidden)
		}
	}
	for _, want := range []string{"Edit Album", "Change Artwork", "Match to MB", "Download ZIP"} {
		if !strings.Contains(body3, want) {
			t.Fatalf("unmatched album page missing %q", want)
		}
	}
	if strings.Contains(body3, "id=\"match-album-modal\"") && strings.Contains(body3, "function openMatchAlbumModal()") {
		t.Fatal("release_detail.html must not contain inline match-album script")
	}

	// 4. Matched release detail page renders management controls and canonical artist back-link.
	rec4 := httptest.NewRecorder()
	h.ServeHTTP(rec4, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relMBID, nil))
	if rec4.Code != http.StatusOK {
		t.Fatalf("GET /releases/mbz/%s = %d, want 200", relMBID, rec4.Code)
	}
	body4 := rec4.Body.String()
	for _, forbidden := range []string{"Remote MBZ View", "Local View"} {
		if strings.Contains(body4, forbidden) {
			t.Fatalf("matched release page must not contain %q", forbidden)
		}
	}
	for _, want := range []string{
		"Edit Album",
		"Change Artwork",
		"Re-match to MB",
		"Download ZIP",
		`/artists/mbz/` + artMBID,
	} {
		if !strings.Contains(body4, want) {
			t.Fatalf("matched release page missing %q", want)
		}
	}
}
