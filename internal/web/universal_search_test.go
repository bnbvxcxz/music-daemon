package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

type universalSearchStubCatalog struct {
	releasesByRG  map[string][]domain.Release
	releaseByMBID map[string]domain.Release
	artistByMBID  map[string]mb.ArtistProfile
}

func (s *universalSearchStubCatalog) SearchCatalog(context.Context, string) (mb.CatalogSearchResult, error) {
	return mb.CatalogSearchResult{}, nil
}

func (s *universalSearchStubCatalog) GetArtistProfile(_ context.Context, mbid string) (mb.ArtistProfile, error) {
	return s.artistByMBID[mbid], nil
}

func (s *universalSearchStubCatalog) GetRelease(_ context.Context, mbid string) (domain.Release, error) {
	return s.releaseByMBID[mbid], nil
}

func (s *universalSearchStubCatalog) GetReleaseGroupReleases(_ context.Context, rgMBID string) ([]domain.Release, error) {
	return s.releasesByRG[rgMBID], nil
}

func (s *universalSearchStubCatalog) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (s *universalSearchStubCatalog) SearchReleases(context.Context, string, int) ([]domain.Release, error) {
	return nil, nil
}

func (s *universalSearchStubCatalog) SearchRecordings(context.Context, string, int) ([]mb.RecordingSearchHit, error) {
	return nil, nil
}

func TestUniversalSearchMBIDAndURLResolution(t *testing.T) {
	rgID := "11111111-1111-4111-8111-111111111111"
	relID := "22222222-2222-4222-8222-222222222222"
	artID := "33333333-3333-4333-8333-333333333333"

	sb := NewStoreBackend(nil, nil, nil, nil)
	sb.SetCatalogFetcher(&universalSearchStubCatalog{
		releasesByRG: map[string][]domain.Release{
			rgID: {{MBID: relID, ReleaseGroupMBID: rgID, Title: "Dummy", ArtistCredit: "Portishead"}},
		},
		releaseByMBID: map[string]domain.Release{
			relID: {MBID: relID, ReleaseGroupMBID: rgID, Title: "Dummy", ArtistCredit: "Portishead"},
		},
		artistByMBID: map[string]mb.ArtistProfile{
			artID: {MBID: artID, Name: "Portishead", Type: "Group"},
		},
	})

	// 1. MusicBrainz release-group URL redirects straight to /release-groups/mbz/{rgID}.
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/search?scope=unified&q=https://musicbrainz.org/release-group/"+rgID, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/release-groups/mbz/"+rgID {
		t.Fatalf("rg URL search = %d location=%q, want 303 /release-groups/mbz/%s", rec.Code, rec.Header().Get("Location"), rgID)
	}

	// 2. Prefixed release:mbid redirects to its parent release-group with ?release={relID}.
	req2 := httptest.NewRequest(http.MethodGet, "/search?scope=unified&q=release:"+relID, nil)
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	wantRelLoc := "/release-groups/mbz/" + rgID + "?release=" + relID
	if rec2.Code != http.StatusSeeOther || rec2.Header().Get("Location") != wantRelLoc {
		t.Fatalf("release:mbid search = %d location=%q, want 303 %s", rec2.Code, rec2.Header().Get("Location"), wantRelLoc)
	}

	// 3. Bare UUID falls through release-group -> release -> artist and hits artist.
	view, ok := sb.ResolveSearchMBIDRemote(context.Background(), artID)
	if !ok || view.ExactTargetURL != "/artists/mbz/"+artID {
		t.Fatalf("bare artist UUID resolve = (%+v, %v)", view, ok)
	}
}
