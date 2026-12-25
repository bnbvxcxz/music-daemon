package app

import (
	"context"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

type stubMBIDCatalog struct {
	CatalogFetcher
}

func (stubMBIDCatalog) GetArtistProfile(context.Context, string) (mb.ArtistProfile, error) {
	return mb.ArtistProfile{}, nil
}

func (stubMBIDCatalog) SearchCatalog(context.Context, string) (mb.CatalogSearchResult, error) {
	return mb.CatalogSearchResult{}, nil
}

func (stubMBIDCatalog) GetRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (stubMBIDCatalog) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (stubMBIDCatalog) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	return nil, nil
}

func TestRefreshSearchMBIDClearsLoadingNow(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCatalogFetcher(stubMBIDCatalog{})
	mbid := "11111111-1111-4111-8111-111111111111"
	if err := sb.RefreshSearch(context.Background(), mbid); err != nil {
		t.Fatalf("RefreshSearch: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sb.cat.mu.RLock()
		_, stillLoading := sb.cat.loadingAt["search:"+mbid]
		sb.cat.mu.RUnlock()
		st, _ := sb.cat.searches.Get(mbid)
		if !stillLoading && st.Status == "not_found" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected RefreshSearch MBID path to clear loadingAt and set status=not_found")
}
