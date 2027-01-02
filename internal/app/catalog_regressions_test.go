package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

func TestGetArtistDetailResolvesStubReleaseToOwnedAndUnmatched(t *testing.T) {
	const (
		artistMBID   = "11111111-1111-4111-8111-111111111111"
		rgOwnedID    = "22222222-2222-4222-8222-222222222222"
		relOwnedStub = "33333333-3333-4333-8333-333333333333"
		rgMissingID  = "44444444-4444-4444-8444-444444444444"
	)

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.lib.snapshot = &librarySnapshot{
		allTracks: []LibraryTrackRow{
			{
				TrackRow: TrackRow{
					ID:           101,
					Path:         "/music/Artist/Owned/01.flac",
					Title:        "Track 1",
					ArtistCredit: "Demo Artist",
					ReleaseMBID:  relOwnedStub,
					QualityLabel: "FLAC",
					Owned:        true,
				},
				AlbumArtist: "Demo Artist",
				AlbumTitle:  "Owned Album",
				Year:        2022,
			},
			{
				TrackRow: TrackRow{
					ID:           102,
					Path:         "/music/Artist/Bootleg/01.flac",
					Title:        "Track B",
					ArtistCredit: "Demo Artist",
					QualityLabel: "MP3",
					Owned:        true,
				},
				AlbumArtist: "Demo Artist",
				AlbumTitle:  "Live Bootleg Unmatched",
				Year:        2021,
			},
		},
		releaseRGMap: map[string]string{},
	}
	sb.cat.relCache = map[string]cachedReleaseMeta{
		relOwnedStub: {
			Release: domain.Release{
				MBID:             relOwnedStub,
				ReleaseGroupMBID: rgOwnedID,
				Title:            "Owned Album",
			},
			CheckedAt: time.Now(),
		},
	}
	// Populate byNormArtist index matching snapshot construction.
	sb.lib.snapshot.byNormArtist = map[string][]int{
		matcher.NormalizeText("Demo Artist"): {0, 1},
	}

	view := ArtistDetailView{
		Artist: ArtistRow{MBID: artistMBID, Name: "Demo Artist"},
		Profile: mb.ArtistProfile{
			MBID: artistMBID,
			Name: "Demo Artist",
			Albums: []domain.ReleaseGroup{
				{MBID: rgOwnedID, Title: "Owned Album", PrimaryType: "Album"},
				{MBID: rgMissingID, Title: "Missing Album", PrimaryType: "Album"},
			},
		},
		Status: "ready",
	}

	got := sb.enrichArtistDetailFromDB(context.Background(), view)
	if len(got.Albums) != 2 {
		t.Fatalf("Albums = %d, want 2", len(got.Albums))
	}
	if got.Albums[0].StatusLabel != "Owned" || got.Albums[0].LocalDetailURL != "/albums/local/101" || got.Albums[0].ReleaseMBID != relOwnedStub {
		t.Fatalf("expected owned stub album resolved onto unified card, got %+v", got.Albums[0])
	}
	if got.Albums[1].StatusLabel != "Not Downloaded" {
		t.Fatalf("expected unowned release status 'Not Downloaded', got %q", got.Albums[1].StatusLabel)
	}
	if len(got.UnmatchedLocalAlbums) != 1 || got.UnmatchedLocalAlbums[0].Title != "Live Bootleg Unmatched" {
		t.Fatalf("expected 1 unmatched local album, got %+v", got.UnmatchedLocalAlbums)
	}
	if len(got.MismatchedAlbums) != 0 {
		t.Fatalf("expected 0 mismatched albums when stub resolves to profile RG and unmatched is unrelated, got %+v", got.MismatchedAlbums)
	}
}

func TestGetLocalArtistDetailStaysLocalWhenNotTriggeredRemote(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	const artistMBID = "55555555-5555-4555-8555-555555555555"
	const relMBID = "66666666-6666-4666-8666-666666666666"

	sb.cat.relCache = map[string]cachedReleaseMeta{
		relMBID: {
			Release: domain.Release{
				MBID:         relMBID,
				ArtistMBIDs:  []string{artistMBID},
				ArtistCredit: "Local Band",
			},
			CheckedAt: time.Now(),
		},
	}
	sb.lib.snapshot = &librarySnapshot{
		allTracks: []LibraryTrackRow{
			{
				TrackRow: TrackRow{
					ID:           201,
					Path:         "/music/Local Band/Debut/01.flac",
					Title:        "Intro",
					ArtistCredit: "Local Band",
					ReleaseMBID:  relMBID,
					Owned:        true,
				},
				AlbumArtist: "Local Band",
				AlbumTitle:  "Debut",
			},
		},
		byNormArtist: map[string][]int{matcher.NormalizeText("Local Band"): {0}},
	}

	view, err := sb.GetLocalArtistDetail(context.Background(), "Local Band", false)
	if err != nil {
		t.Fatalf("GetLocalArtistDetail: %v", err)
	}
	if !view.IsLocalOnly || view.ShowRemoteMB {
		t.Fatalf("expected IsLocalOnly=true and ShowRemoteMB=false, got IsLocalOnly=%v ShowRemoteMB=%v", view.IsLocalOnly, view.ShowRemoteMB)
	}
	if view.RemoteArtistMBID != artistMBID {
		t.Fatalf("expected RemoteArtistMBID=%s for Local<->Remote toggle, got %q", artistMBID, view.RemoteArtistMBID)
	}
	if len(view.LocalAlbums) != 1 || view.LocalAlbums[0].Title != "Debut" {
		t.Fatalf("expected 1 local album Debut, got %+v", view.LocalAlbums)
	}
}

func TestFetchRemoteCoverCachedAsyncDoesNotBlockOnSlowUpstream(t *testing.T) {
	const slowMBID = "77777777-7777-4777-8777-777777777777"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(400 * time.Millisecond)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCoverBaseURL(ts.URL)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = sb.Shutdown(ctx)
	})

	start := time.Now()
	data, ct := sb.FetchRemoteCoverCachedAsync(context.Background(), slowMBID)
	elapsed := time.Since(start)
	if len(data) != 0 || ct != "" {
		t.Fatalf("expected immediate empty miss, got len=%d ct=%q", len(data), ct)
	}
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("FetchRemoteCoverCachedAsync blocked for %v, want fast non-blocking return", elapsed)
	}
}

func TestMergeUnifiedSearchKeepsLocalScopeLinksLocal(t *testing.T) {
	view := SearchView{
		Query: "midori",
		Scope: "local",
		LocalArtists: []LibraryArtistRow{
			{Name: "Midori", MBID: "88888888-8888-4888-8888-888888888888", AlbumCount: 2, TrackCount: 15},
		},
		LocalAlbums: []LibraryAlbumRow{
			{
				ReleaseMBID:     "99999999-9999-4999-8999-999999999999",
				Title:           "Aratamemashite",
				AlbumArtist:     "Midori",
				FirstTrackID:    55,
				DetailURL:       "/albums/local/55",
				RemoteDetailURL: "/releases/mbz/99999999-9999-4999-8999-999999999999",
			},
		},
		Result: mb.CatalogSearchResult{
			Artists: []mb.ArtistSearchHit{{MBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Name: "Remote Only"}},
		},
	}

	MergeUnifiedSearch(&view)
	if len(view.UnifiedArtists) != 1 || view.UnifiedArtists[0].DetailURL != "/artists/local?name=Midori" {
		t.Fatalf("local search artists should stay local without remote hits, got %+v", view.UnifiedArtists)
	}
	if len(view.UnifiedAlbums) != 1 || view.UnifiedAlbums[0].DetailURL != "/albums/local/55" {
		t.Fatalf("local search albums should stay /albums/local/{id}, got %+v", view.UnifiedAlbums)
	}
}

func TestLogLevelFilteringSuppressesDebugByDefault(t *testing.T) {
	defer domain.SetLogLevel("info")
	domain.SetLogLevel("info")

	lb := NewLogBuffer(16)
	var stderrBuf bytes.Buffer
	fw := NewLevelFilteredWriter(&stderrBuf)

	_, _ = lb.Write([]byte("2026/12/13 10:00:00 DEBUG splitter: noisy trace\n2026/12/13 10:00:01 library scan finished: ok\n2026/12/13 10:00:02 ERROR scan failed: boom\n"))
	_, _ = fw.Write([]byte("2026/12/13 10:00:00 DEBUG covers: noisy\n2026/12/13 10:00:01 INFO hello\n"))

	entries := lb.Entries("ALL", "", 20)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries when LOG_LEVEL=info, got %d (%+v)", len(entries), entries)
	}
	if bytes.Contains(stderrBuf.Bytes(), []byte("DEBUG")) || !bytes.Contains(stderrBuf.Bytes(), []byte("INFO hello")) {
		t.Fatalf("stderr writer did not filter DEBUG cleanly: %q", stderrBuf.String())
	}

	domain.SetLogLevel("debug")
	_, _ = lb.Write([]byte("2026/12/13 10:00:03 DEBUG splitter: visible now\n"))
	entries = lb.Entries("DEBUG", "", 20)
	if len(entries) != 1 || entries[0].Message != "DEBUG splitter: visible now" {
		t.Fatalf("expected DEBUG entry when LOG_LEVEL=debug, got %+v", entries)
	}
}

func TestHomonymArtistsWithDistinctMBIDsStaySeparate(t *testing.T) {
	agg := NewLibraryAggregator()
	ctx := context.Background()
	tr1 := LibraryTrackRow{
		TrackRow:    TrackRow{ID: 1, Path: "/music/Nirvana-UK/01.flac", ArtistCredit: "Nirvana", Title: "Pentecost Hotel"},
		AlbumArtist: "Nirvana",
		AlbumTitle:  "The Story of Simon Simopath",
		ArtistMBID:  "11111111-1111-4111-8111-111111111111",
	}
	tr2 := LibraryTrackRow{
		TrackRow:    TrackRow{ID: 2, Path: "/music/Nirvana-US/01.flac", ArtistCredit: "Nirvana", Title: "Smells Like Teen Spirit"},
		AlbumArtist: "Nirvana",
		AlbumTitle:  "Nevermind",
		ArtistMBID:  "22222222-2222-4222-8222-222222222222",
	}
	agg.AddTrack(ctx, tr1, "dir:/music/Nirvana-UK|simon", "album_artists", nil)
	agg.AddTrack(ctx, tr2, "dir:/music/Nirvana-US|nevermind", "album_artists", nil)
	_, artists, _ := agg.BuildSorted(LibraryQuery{Tab: "artists", Sort: "album", Dir: "asc"})
	if len(artists) != 2 {
		t.Fatalf("expected 2 separate homonym artists when ArtistMBID differs, got %d (%+v)", len(artists), artists)
	}

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	suggestions := sb.suggestOfflineArtistMerges(ctx, artists, []LibraryTrackRow{tr1, tr2})
	if len(suggestions) != 0 {
		t.Fatalf("expected no merge suggestion for homonyms with distinct MBIDs, got %+v", suggestions)
	}
}

func TestReleaseGroupPrimaryEditionAndTracklistScoring(t *testing.T) {
	ed1 := domain.Release{
		MBID:   "11111111-1111-4111-8111-111111111111",
		Status: "Official",
		Tracks: []domain.TrackManifest{
			{Position: 1, RecordingMBID: "aaaa1111-1111-4111-8111-111111111111", DurationMS: 180000},
			{Position: 2, RecordingMBID: "bbbb2222-2222-4222-8222-222222222222", DurationMS: 200000},
		},
	}
	ed2 := domain.Release{
		MBID:   "22222222-2222-4222-8222-222222222222",
		Status: "Official",
		Tracks: []domain.TrackManifest{
			{Position: 1, RecordingMBID: "cccc3333-3333-4333-8333-333333333333", DurationMS: 120000},
		},
	}
	editions := []domain.Release{ed1, ed2}
	inLib := map[string]bool{ed1.MBID: true}

	// Primary edition takes precedence when no explicit ?release= is given.
	if got := selectReleaseGroupEdition("", ed2.MBID, editions, inLib); got != ed2.MBID {
		t.Fatalf("selectReleaseGroupEdition with primary = %q, want %q", got, ed2.MBID)
	}
	// Explicit ?release= overrides primary edition.
	if got := selectReleaseGroupEdition(ed1.MBID, ed2.MBID, editions, inLib); got != ed1.MBID {
		t.Fatalf("selectReleaseGroupEdition with explicit = %q, want %q", got, ed1.MBID)
	}

	localTracks := []TrackRow{
		{RecordingMBID: "aaaa1111-1111-4111-8111-111111111111", DurationMS: 180500},
		{RecordingMBID: "bbbb2222-2222-4222-8222-222222222222", DurationMS: 199500},
	}
	if s1, s2 := ScoreReleaseTracklistMatch(localTracks, ed1), ScoreReleaseTracklistMatch(localTracks, ed2); s1 <= s2 {
		t.Fatalf("expected ed1 (%d) to outscore ed2 (%d)", s1, s2)
	}
}

func TestClassifyLocalArtistDiscographySections(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	view := &ArtistDetailView{
		LocalAlbums: []LibraryAlbumRow{
			{Title: "Debut LP", AlbumArtist: "Midori", TrackCount: 10},
			{Title: "First EP", AlbumArtist: "Midori", TrackCount: 4},
			{Title: "Pilot Single", AlbumArtist: "Midori", TrackCount: 2},
			{Title: "Greatest Hits", AlbumArtist: "Midori", TrackCount: 16},
			{Title: "Anime OST", AlbumArtist: "Various Artists", TrackCount: 20},
		},
	}
	sb.classifyLocalArtistDiscography(context.Background(), view, []string{"Midori"})
	if len(view.LocalAlbumsMain) != 1 || view.LocalAlbumsMain[0].Title != "Debut LP" {
		t.Fatalf("LocalAlbumsMain = %+v", view.LocalAlbumsMain)
	}
	if len(view.LocalEPs) != 1 || view.LocalEPs[0].Title != "First EP" {
		t.Fatalf("LocalEPs = %+v", view.LocalEPs)
	}
	if len(view.LocalSingles) != 1 || view.LocalSingles[0].Title != "Pilot Single" {
		t.Fatalf("LocalSingles = %+v", view.LocalSingles)
	}
	if len(view.LocalCompilations) != 1 || view.LocalCompilations[0].Title != "Greatest Hits" {
		t.Fatalf("LocalCompilations = %+v", view.LocalCompilations)
	}
	if len(view.LocalAppearsOn) != 1 || view.LocalAppearsOn[0].Title != "Anime OST" {
		t.Fatalf("LocalAppearsOn = %+v", view.LocalAppearsOn)
	}
	if got := ClassifyRGCategory("Album", []string{"Live"}); got != "live" {
		t.Fatalf("Live category = %q", got)
	}
	if got := ClassifyRGCategory("Album", []string{"Remix"}); got != "remix" {
		t.Fatalf("Remix category = %q", got)
	}
	if got := ClassifyRGCategory("Album", []string{"Soundtrack"}); got != "soundtrack" {
		t.Fatalf("Soundtrack category = %q", got)
	}
	if got := ClassifyRGCategory("Album", []string{"Compilation"}); got != "compilation" {
		t.Fatalf("Compilation category = %q", got)
	}
	for _, sec := range []string{"Spokenword", "Demo", "DJ-mix", "Interview"} {
		if got := ClassifyRGCategory("Album", []string{sec}); got != "appears_on" {
			t.Fatalf("%s category = %q, want appears_on", sec, got)
		}
		if badge := ReleaseGroupTypeBadge("Album", []string{sec}, "appears_on"); badge != sec {
			t.Fatalf("%s badge = %q, want %q", sec, badge, sec)
		}
	}
}

type failIfCalledCatalog struct {
	CatalogFetcher
	called int
}

func (f *failIfCalledCatalog) GetRelease(context.Context, string) (domain.Release, error) {
	f.called++
	return domain.Release{}, errors.New("unexpected remote GetRelease")
}

func (f *failIfCalledCatalog) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	f.called++
	return domain.Release{}, errors.New("unexpected remote ResolveBestRelease")
}

func TestResolveWantedMetadataDoesNotCallRemoteMBOnCacheMiss(t *testing.T) {
	cat := &failIfCalledCatalog{}
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.catalog = cat
	mbid := "11111111-2222-4333-8444-555555555555"
	for _, kind := range []domain.WantedKind{
		domain.WantedKindRelease,
		domain.WantedKindReleaseGroup,
		domain.WantedKindRecording,
	} {
		artist, title := sb.resolveWantedMetadata(context.Background(), kind, mbid, "", "")
		if artist != "Unknown Artist" || title != "MBID 11111111" {
			t.Fatalf("kind=%s got (%q, %q), want placeholder", kind, artist, title)
		}
	}
	if cat.called != 0 {
		t.Fatalf("expected 0 remote MB calls on cache miss, got %d", cat.called)
	}
}

type syncTestCatalog struct {
	CatalogFetcher
	getReleaseFn func(context.Context, string) (domain.Release, error)
	rgReleasesFn func(context.Context, string) ([]domain.Release, error)
	resolveCalls int
	rgCalls      int
}

func (s *syncTestCatalog) GetRelease(ctx context.Context, id string) (domain.Release, error) {
	return s.getReleaseFn(ctx, id)
}

func (s *syncTestCatalog) GetReleaseGroupReleases(ctx context.Context, id string) ([]domain.Release, error) {
	s.rgCalls++
	return s.rgReleasesFn(ctx, id)
}

func (s *syncTestCatalog) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	s.resolveCalls++
	return domain.Release{}, errors.New("unexpected ResolveBestRelease")
}

func TestRunReleaseSyncNoInvalidFallbackOn503AndSingleRGFetch(t *testing.T) {
	const (
		relMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID  = "22222222-2222-4222-8222-222222222222"
	)

	t.Run("503 does not call ResolveBestRelease", func(t *testing.T) {
		cat := &syncTestCatalog{
			getReleaseFn: func(context.Context, string) (domain.Release, error) {
				return domain.Release{}, &mb.APIError{StatusCode: http.StatusServiceUnavailable}
			},
			rgReleasesFn: func(context.Context, string) ([]domain.Release, error) { return nil, nil },
		}
		sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
		sb.catalog = cat
		if ok := sb.runReleaseSync(context.Background(), relMBID); ok {
			t.Fatalf("expected false on 503")
		}
		if cat.resolveCalls != 0 {
			t.Fatalf("expected 0 ResolveBestRelease calls on 503, got %d", cat.resolveCalls)
		}
	})

	t.Run("valid sync fetches GetReleaseGroupReleases once", func(t *testing.T) {
		cat := &syncTestCatalog{
			getReleaseFn: func(_ context.Context, id string) (domain.Release, error) {
				return domain.Release{
					MBID:             id,
					ReleaseGroupMBID: rgMBID,
					Title:            "Album",
					Status:           "Official",
					Tracks:           []domain.TrackManifest{{Title: "Track 1", DurationMS: 180000}},
				}, nil
			},
			rgReleasesFn: func(context.Context, string) ([]domain.Release, error) {
				return []domain.Release{{MBID: relMBID, ReleaseGroupMBID: rgMBID, Status: "Official"}}, nil
			},
		}
		sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
		sb.catalog = cat
		if ok := sb.runReleaseSync(context.Background(), relMBID); !ok {
			t.Fatalf("expected true on valid release sync")
		}
		if cat.rgCalls != 1 {
			t.Fatalf("expected 1 GetReleaseGroupReleases call, got %d", cat.rgCalls)
		}
		if cat.resolveCalls != 0 {
			t.Fatalf("expected 0 ResolveBestRelease calls, got %d", cat.resolveCalls)
		}
	})
}
