package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

type universalSearchStubCatalog struct {
	releasesByRG    map[string][]domain.Release
	releaseByMBID   map[string]domain.Release
	recordingByMBID map[string]domain.TrackManifest
	artistByMBID    map[string]mb.ArtistProfile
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

func (s *universalSearchStubCatalog) GetRecording(_ context.Context, mbid string) (domain.TrackManifest, error) {
	return s.recordingByMBID[mbid], nil
}

func TestUniversalSearchMBIDAndURLResolution(t *testing.T) {
	rgID := "11111111-1111-4111-8111-111111111111"
	relID := "22222222-2222-4222-8222-222222222222"
	artID := "33333333-3333-4333-8333-333333333333"

	recID := "44444444-4444-4444-8444-444444444444"
	missID := "99999999-9999-4999-8999-999999999999"

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCatalogFetcher(&universalSearchStubCatalog{
		releasesByRG: map[string][]domain.Release{
			rgID: {{MBID: relID, ReleaseGroupMBID: rgID, Title: "Dummy", ArtistCredit: "Portishead"}},
		},
		releaseByMBID: map[string]domain.Release{
			relID: {MBID: relID, ReleaseGroupMBID: rgID, Title: "Dummy", ArtistCredit: "Portishead"},
		},
		recordingByMBID: map[string]domain.TrackManifest{
			recID: {RecordingMBID: recID, Title: "Sour Times", ArtistCredit: "Portishead", DurationMS: 254000},
		},
		artistByMBID: map[string]mb.ArtistProfile{
			artID: {MBID: artID, Name: "Portishead", Type: "Group"},
			recID: {MBID: recID, Name: "Colliding Artist", Type: "Person"},
		},
	})

	// 1. MusicBrainz release-group URL resolves via /search/results async poll with HX-Redirect.
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search/results?scope=unified&q=https://musicbrainz.org/release-group/"+rgID, nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "/release-groups/mbz/"+rgID {
		t.Fatalf("rg URL search poll = %d HX-Redirect=%q, want 200 /release-groups/mbz/%s", rec.Code, rec.Header().Get("HX-Redirect"), rgID)
	}

	// 2. Prefixed release:mbid resolves via /search/results to its parent release-group with ?release={relID}.
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search/results?scope=unified&q=release:"+relID, nil)
	req2.Header.Set("HX-Request", "true")
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	wantRelLoc := "/release-groups/mbz/" + rgID + "?release=" + relID
	if rec2.Code != http.StatusOK || rec2.Header().Get("HX-Redirect") != wantRelLoc {
		t.Fatalf("release:mbid search poll = %d HX-Redirect=%q, want 200 %s", rec2.Code, rec2.Header().Get("HX-Redirect"), wantRelLoc)
	}

	// 3. Bare UUID falls through release-group -> release -> recording -> artist.
	//    When a UUID matches both recording and artist, recording wins.
	recView, ok := sb.ResolveSearchMBIDRemote(context.Background(), recID)
	if !ok || recView.Result.TopResult == nil || recView.Result.TopResult.Kind != "recording" {
		t.Fatalf("bare recording UUID resolve = (%+v, %v), want recording preference over artist", recView, ok)
	}

	view, ok := sb.ResolveSearchMBIDRemote(context.Background(), artID)
	if !ok || view.ExactTargetURL != "/artists/mbz/"+artID {
		t.Fatalf("bare artist UUID resolve = (%+v, %v)", view, ok)
	}

	// 4. Unknown MBID returns clear "MBID not found on MusicBrainz" state on /search/results poll.
	reqMiss := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search/results?scope=unified&q="+missID, nil)
	recMiss := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusOK || !strings.Contains(recMiss.Body.String(), "MBID not found on MusicBrainz") {
		t.Fatalf("missing MBID search poll = %d, expected 'MBID not found on MusicBrainz' in body", recMiss.Code)
	}
}
