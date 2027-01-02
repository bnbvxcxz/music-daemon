package app

import (
	"context"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type stubCatalogForCacheTest struct {
	CatalogFetcher
	rel domain.Release
	eds []domain.Release
}

func (s *stubCatalogForCacheTest) GetRelease(_ context.Context, _ string) (domain.Release, error) {
	return s.rel, nil
}

func (s *stubCatalogForCacheTest) GetReleaseGroupReleases(_ context.Context, _ string) ([]domain.Release, error) {
	return s.eds, nil
}

func TestRunReleaseSyncWritesOnlyEntityCache(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()

	const (
		relMBID = "11111111-1111-1111-1111-111111111111"
		rgMBID  = "22222222-2222-2222-2222-222222222222"
	)
	rel := domain.Release{
		MBID:             relMBID,
		ReleaseGroupMBID: rgMBID,
		Title:            "Cache Test Album",
		ArtistCredit:     "Test Artist",
		Tracks: []domain.TrackManifest{
			{Position: 1, DiscNumber: 1, Title: "Track 1", DurationMS: 180000},
		},
	}

	b := NewStoreBackend(ctx, st, nil, nil, nil)
	b.SetCatalogFetcher(&stubCatalogForCacheTest{
		rel: rel,
		eds: []domain.Release{rel},
	})

	if !b.runReleaseSync(ctx, relMBID) {
		t.Fatal("expected runReleaseSync to succeed")
	}

	// Must be present in mb_entity_cache.
	var cachedRel cachedReleaseMeta
	if found, _ := store.GetEntityCacheJSON(ctx, st, store.EntityCacheKindRelease, relMBID, time.Hour, &cachedRel); !found {
		t.Fatal("expected release cached in mb_entity_cache")
	}
	var cachedEds []domain.Release
	if found, _ := store.GetEntityCacheJSON(ctx, st, store.EntityCacheKindReleaseGroup, rgMBID, time.Hour, &cachedEds); !found || len(cachedEds) != 1 {
		t.Fatalf("expected release group editions in mb_entity_cache, found=%v len=%d", found, len(cachedEds))
	}

	// Must NOT be written redundantly to daemon_state.
	var raw map[string]any
	if ok, err := st.State().GetJSON(ctx, "mb_release_cache:"+relMBID, &raw); err != nil || ok {
		t.Fatalf("expected no daemon_state write for mb_release_cache:%s (ok=%v err=%v)", relMBID, ok, err)
	}
	var rawEds []domain.Release
	if ok, err := st.State().GetJSON(ctx, "mb_rg_editions:"+rgMBID, &rawEds); err != nil || ok {
		t.Fatalf("expected no daemon_state write for mb_rg_editions:%s (ok=%v err=%v)", rgMBID, ok, err)
	}
}
