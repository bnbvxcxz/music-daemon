package worker

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestIsTransientMBStaleFallbackErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"mb 503", &mb.APIError{StatusCode: http.StatusServiceUnavailable}, true},
		{"mb 429", &mb.APIError{StatusCode: http.StatusTooManyRequests}, true},
		{"http 503", &httpclient.HTTPStatusError{StatusCode: http.StatusServiceUnavailable}, true},
		{"http 429", &httpclient.HTTPStatusError{StatusCode: http.StatusTooManyRequests}, true},
		{"breaker open", mb.ErrUpstreamPaused, true},
		{"mb 404", &mb.APIError{StatusCode: http.StatusNotFound}, false},
		{"http 404", &httpclient.HTTPStatusError{StatusCode: http.StatusNotFound}, false},
		{"invalid mbid", errors.New("invalid mbid"), false},
	}
	for _, tc := range cases {
		if got := isTransientMBStaleFallbackErr(tc.err); got != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

type countingCacheMBClient struct {
	artistCalls int
	rgCalls     int
	relCalls    int

	artistRGs []domain.ReleaseGroup
	rgRels    []domain.Release
	rel       domain.Release

	artistErr error
	rgErr     error
	relErr    error
}

func (m *countingCacheMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	m.artistCalls++
	return m.artistRGs, m.artistErr
}

func (m *countingCacheMBClient) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	m.rgCalls++
	return m.rgRels, m.rgErr
}

func (m *countingCacheMBClient) GetRelease(context.Context, string) (domain.Release, error) {
	m.relCalls++
	return m.rel, m.relErr
}

func (m *countingCacheMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return m.rel, m.relErr
}

func TestWorkerMetadataCacheHitMissAnd503NoPoison(t *testing.T) {
	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
		relMBID    = "33333333-3333-4333-8333-333333333333"
	)
	ctx := context.Background()
	st := openTestPostgres(t)
	mbCli := &countingCacheMBClient{
		artistRGs: []domain.ReleaseGroup{{MBID: rgMBID, ArtistMBID: artistMBID, Title: "Cached Album", PrimaryType: "Album"}},
		rgRels:    []domain.Release{{MBID: relMBID, ReleaseGroupMBID: rgMBID, Title: "Cached Album", Status: "Official"}},
		rel: domain.Release{
			MBID:             relMBID,
			ReleaseGroupMBID: rgMBID,
			Title:            "Cached Album",
			Status:           "Official",
			Tracks:           []domain.TrackManifest{{Title: "Track 1", DurationMS: 180000}},
		},
	}
	w := &Worker{st: st, mb: mbCli}

	// 1. Cold miss populates cache; second call hits cache with 0 extra MB calls.
	rgs, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("artist cold miss = (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}
	rgs, err = w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("artist warm hit should skip MB call: (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}

	rels, err := w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL)
	if err != nil || len(rels) != 1 || mbCli.rgCalls != 1 {
		t.Fatalf("rg cold miss = (%v, %v, calls=%d)", rels, err, mbCli.rgCalls)
	}
	rels, err = w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL)
	if err != nil || len(rels) != 1 || mbCli.rgCalls != 1 {
		t.Fatalf("rg warm hit should skip MB call: (%v, %v, calls=%d)", rels, err, mbCli.rgCalls)
	}

	rel, err := w.cachedGetRelease(ctx, relMBID, releaseCacheTTL)
	if err != nil || len(rel.Tracks) != 1 || mbCli.relCalls != 1 {
		t.Fatalf("release cold miss = (%+v, %v, calls=%d)", rel, err, mbCli.relCalls)
	}
	rel, err = w.cachedGetRelease(ctx, relMBID, releaseCacheTTL)
	if err != nil || len(rel.Tracks) != 1 || mbCli.relCalls != 1 {
		t.Fatalf("release warm hit should skip MB call: (%+v, %v, calls=%d)", rel, err, mbCli.relCalls)
	}

	// 2. Stale entry falls back on MB 503 without overwriting cache.
	staleAt := time.Now().UTC().Add(-10 * 24 * time.Hour)
	relStaleAt := time.Now().UTC().Add(-40 * 24 * time.Hour)
	if _, err := st.DB().ExecContext(ctx, `UPDATE mb_entity_cache SET cached_at = $1 WHERE kind IN ('artist_rgs', 'release_group')`, staleAt); err != nil {
		t.Fatalf("age artist/rg cache: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE mb_entity_cache SET cached_at = $1 WHERE kind = 'release'`, relStaleAt); err != nil {
		t.Fatalf("age release cache: %v", err)
	}

	err503 := &httpclient.HTTPStatusError{StatusCode: http.StatusServiceUnavailable}
	mbCli.artistErr = err503
	mbCli.rgErr = err503
	mbCli.relErr = err503

	if got, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("artist stale 503 fallback failed: (%v, %v)", got, err)
	}
	if got, err := w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("rg stale 503 fallback failed: (%v, %v)", got, err)
	}
	if got, err := w.cachedGetRelease(ctx, relMBID, releaseCacheTTL); err != nil || len(got.Tracks) != 1 {
		t.Fatalf("release stale 503 fallback failed: (%+v, %v)", got, err)
	}

	var refreshedCount int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM mb_entity_cache WHERE cached_at > $1`, time.Now().UTC().Add(-time.Hour)).Scan(&refreshedCount); err != nil {
		t.Fatalf("check cached_at after 503: %v", err)
	}
	if refreshedCount != 0 {
		t.Fatalf("MB 503 must not overwrite valid cached entries: refreshed=%d", refreshedCount)
	}

	// 3. Uncached 503 returns error and does not poison cache.
	const missingArtist = "44444444-4444-4444-8444-444444444444"
	if _, err := w.cachedListArtistReleaseGroups(ctx, missingArtist, artistReleaseGroupsCacheTTL); err == nil {
		t.Fatal("expected error for uncached artist on MB 503")
	}
	if entry, ok, err := st.EntityCache().Get(ctx, store.EntityCacheKindArtistRGs, missingArtist, artistReleaseGroupsCacheTTL); err != nil || ok || entry.PayloadJSON != "" {
		t.Fatalf("uncached MB 503 must not write to cache: ok=%v err=%v", ok, err)
	}

	// 4. Stale entry falls back on HTTP 429 and ErrUpstreamPaused, but NOT on HTTP 404.
	mbCli.artistErr = &mb.APIError{StatusCode: http.StatusTooManyRequests, Endpoint: "/release-group"}
	if got, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("artist stale 429 fallback failed: (%v, %v)", got, err)
	}
	mbCli.artistErr = mb.ErrUpstreamPaused
	if got, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("artist stale ErrUpstreamPaused fallback failed: (%v, %v)", got, err)
	}
	mbCli.artistErr = &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/release-group"}
	if _, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL); err == nil {
		t.Fatal("expected HTTP 404 to propagate instead of serving stale cache")
	}
	mbCli.rgErr = &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/release"}
	if _, err := w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL); err == nil {
		t.Fatal("expected HTTP 404 on release group to propagate instead of serving stale cache")
	}
	mbCli.relErr = &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/release"}
	if _, err := w.cachedGetRelease(ctx, relMBID, releaseCacheTTL); err == nil {
		t.Fatal("expected HTTP 404 on release to propagate instead of serving stale cache")
	}
}

func TestWorkerArtistRGsCacheDoesNotCollideWithArtistDetailView(t *testing.T) {
	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
	)
	ctx := context.Background()
	st := openTestPostgres(t)

	// Simulate web app writing an ArtistDetailView payload under kind="artist".
	artistDetailJSON := `{"status":"ready","profile":{"mbid":"` + artistMBID + `","name":"Perfume"}}`
	if err := st.EntityCache().Put(ctx, store.EntityCacheKindArtist, artistMBID, artistDetailJSON); err != nil {
		t.Fatalf("seed artist detail: %v", err)
	}

	mbCli := &countingCacheMBClient{
		artistRGs: []domain.ReleaseGroup{{MBID: rgMBID, ArtistMBID: artistMBID, Title: "GAME", PrimaryType: "Album"}},
	}
	w := &Worker{st: st, mb: mbCli}

	rgs, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("cachedListArtistReleaseGroups = (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}

	// "artist" entry must remain untouched, and "artist_rgs" must hold the release groups.
	gotDetail, ok, err := st.EntityCache().Get(ctx, store.EntityCacheKindArtist, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || !ok || gotDetail.PayloadJSON != artistDetailJSON {
		t.Fatalf("artist detail cache entry was overwritten: ok=%v err=%v payload=%q", ok, err, gotDetail.PayloadJSON)
	}
	if _, ok, err := st.EntityCache().Get(ctx, store.EntityCacheKindArtistRGs, artistMBID, artistReleaseGroupsCacheTTL); err != nil || !ok {
		t.Fatalf("expected artist_rgs cache entry to be populated: ok=%v err=%v", ok, err)
	}
}

func TestEntityCacheKindsRoundTripWithoutCollision(t *testing.T) {
	const sharedMBID = "55555555-5555-4555-8555-555555555555"
	ctx := context.Background()
	st := openTestPostgres(t)

	kinds := store.AllEntityCacheKinds()
	for _, k := range kinds {
		payload := map[string]string{"kind": string(k)}
		if err := store.PutEntityCacheJSON(ctx, st, k, sharedMBID, payload); err != nil {
			t.Fatalf("PutEntityCacheJSON(%q): %v", k, err)
		}
	}
	for _, k := range kinds {
		var got map[string]string
		found, stale := store.GetEntityCacheJSON(ctx, st, k, sharedMBID, time.Hour, &got)
		if !found || stale || got["kind"] != string(k) {
			t.Fatalf("GetEntityCacheJSON(%q) = (found=%v, stale=%v, got=%v), want kind=%q", k, found, stale, got, k)
		}
	}
}

func TestCachedResolveBestReleaseReusesEditionsAndReleaseCache(t *testing.T) {
	const (
		rgMBID  = "22222222-2222-4222-8222-222222222222"
		relMBID = "33333333-3333-4333-8333-333333333333"
	)
	conn := &memEntityCacheConnector{rows: make(map[string]string)}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })

	mbCli := &countingCacheMBClient{
		rgRels: []domain.Release{{MBID: relMBID, ReleaseGroupMBID: rgMBID, Title: "GAME", Status: "Official", Format: "CD"}},
		rel: domain.Release{
			MBID:             relMBID,
			ReleaseGroupMBID: rgMBID,
			Title:            "GAME",
			Tracks:           []domain.TrackManifest{{Title: "Track 1", DurationMS: 180000}},
		},
	}
	w := &Worker{st: store.New(db), mb: mbCli}

	got1, err := w.cachedResolveBestRelease(context.Background(), rgMBID, releaseGroupCacheTTL)
	if err != nil || got1.MBID != relMBID {
		t.Fatalf("first cachedResolveBestRelease = (%+v, %v)", got1, err)
	}
	got2, err := w.cachedResolveBestRelease(context.Background(), rgMBID, releaseGroupCacheTTL)
	if err != nil || got2.MBID != relMBID {
		t.Fatalf("second cachedResolveBestRelease = (%+v, %v)", got2, err)
	}
	if mbCli.rgCalls != 1 || mbCli.relCalls != 1 {
		t.Fatalf("expected (rgCalls=1, relCalls=1) after two cachedResolveBestRelease calls, got (%d, %d)", mbCli.rgCalls, mbCli.relCalls)
	}
}
