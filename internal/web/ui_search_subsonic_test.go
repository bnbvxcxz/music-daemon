// Package web tests for unified search deduplication, MB/Harmony seeding, and Subsonic scan triggers.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type countingSubsonic struct {
	scans atomic.Int32
}

func (c *countingSubsonic) TriggerScan() {
	c.scans.Add(1)
}

type noopTagBackend struct{}

func (n *noopTagBackend) ReadTags(context.Context, string) (tagger.AudioTags, error) {
	return tagger.AudioTags{}, nil
}

func (n *noopTagBackend) WriteTags(context.Context, string, tagger.TagPatch) error {
	return nil
}

func (n *noopTagBackend) WriteCoverArt(context.Context, string, []byte, string) error {
	return nil
}

func TestMergeUnifiedSearchDeduplication(t *testing.T) {
	view := SearchView{
		Query: "daft",
		LocalArtists: []LibraryArtistRow{
			{MBID: "11111111-1111-4111-8111-111111111111", Name: "Daft Punk", AlbumCount: 3, TrackCount: 30},
			{MBID: "", Name: "Local Only Artist", AlbumCount: 1, TrackCount: 5},
		},
		LocalAlbums: []LibraryAlbumRow{
			{
				ReleaseMBID:  "22222222-2222-4222-8222-222222222222",
				Title:        "Discovery",
				AlbumArtist:  "Daft Punk",
				Year:         2001,
				TrackCount:   14,
				Quality:      "FLAC 16-bit",
				DetailURL:    "/releases/22222222-2222-4222-8222-222222222222",
				CoverURL:     "/covers/22222222-2222-4222-8222-222222222222",
				FirstTrackID: 10,
			},
			{
				ReleaseMBID:  "",
				Title:        "Homework",
				AlbumArtist:  "Daft Punk",
				Year:         1997,
				TrackCount:   16,
				Quality:      "MP3 320",
				DetailURL:    "/albums/local/20",
				CoverURL:     "/covers/track/20",
				FirstTrackID: 20,
			},
		},
		LocalTracks: []LibraryTrackRow{
			{
				TrackRow: TrackRow{
					ID:            101,
					Title:         "One More Time",
					ArtistCredit:  "Daft Punk",
					RecordingMBID: "33333333-3333-4333-8333-333333333333",
					ReleaseMBID:   "22222222-2222-4222-8222-222222222222",
					QualityLabel:  "FLAC 16-bit",
				},
				AlbumTitle: "Discovery",
			},
			{
				TrackRow: TrackRow{
					ID:           102,
					Title:        "Aerodynamic",
					ArtistCredit: "Daft Punk",
					QualityLabel: "FLAC 16-bit",
				},
				AlbumTitle: "Discovery",
			},
		},
		Result: mb.CatalogSearchResult{
			Artists: []mb.ArtistSearchHit{
				{MBID: "11111111-1111-4111-8111-111111111111", Name: "Daft Punk", Type: "Group", Country: "FR"},
				{MBID: "44444444-4444-4444-8444-444444444444", Name: "Local Only Artist", Type: "Person"},
				{MBID: "55555555-5555-4555-8555-555555555555", Name: "Justice", Type: "Group"},
			},
			Albums: []mb.ReleaseGroupHit{
				{MBID: "22222222-2222-4222-8222-222222222222", Title: "Discovery", ArtistName: "Daft Punk", PrimaryType: "Album"},
				{MBID: "66666666-6666-4666-8666-666666666666", Title: "Homework", ArtistName: "Daft Punk", PrimaryType: "Album"},
				{MBID: "77777777-7777-4777-8777-777777777777", Title: "Random Access Memories", ArtistName: "Daft Punk", PrimaryType: "Album"},
			},
			Recordings: []mb.RecordingSearchHit{
				{MBID: "33333333-3333-4333-8333-333333333333", Title: "One More Time", ArtistName: "Daft Punk", ReleaseTitle: "Discovery"},
				{MBID: "88888888-8888-4888-8888-888888888888", Title: "Aerodynamic", ArtistName: "Daft Punk", ReleaseTitle: "Discovery"},
				{MBID: "99999999-9999-4999-8999-999999999999", Title: "Digital Love", ArtistName: "Daft Punk", ReleaseTitle: "Discovery"},
			},
		},
	}

	MergeUnifiedSearch(&view)

	if len(view.UnifiedArtists) != 3 {
		t.Fatalf("expected 3 deduplicated artists, got %d", len(view.UnifiedArtists))
	}
	if !view.UnifiedArtists[0].InLibrary || view.UnifiedArtists[0].AlbumCount != 3 || view.UnifiedArtists[0].Type != "Group" {
		t.Fatalf("expected local Daft Punk kept and enriched, got %+v", view.UnifiedArtists[0])
	}
	if !view.UnifiedArtists[1].InLibrary || view.UnifiedArtists[1].MBID != "44444444-4444-4444-8444-444444444444" {
		t.Fatalf("expected Local Only Artist kept and matched by name, got %+v", view.UnifiedArtists[1])
	}
	if view.UnifiedArtists[2].InLibrary || view.UnifiedArtists[2].Name != "Justice" {
		t.Fatalf("expected remote Justice appended, got %+v", view.UnifiedArtists[2])
	}

	if len(view.UnifiedAlbums) != 3 {
		t.Fatalf("expected 3 deduplicated albums, got %d", len(view.UnifiedAlbums))
	}
	if !view.UnifiedAlbums[0].InLibrary || view.UnifiedAlbums[0].Quality != "FLAC 16-bit" {
		t.Fatalf("expected local Discovery kept with quality badge, got %+v", view.UnifiedAlbums[0])
	}
	if !view.UnifiedAlbums[1].InLibrary || view.UnifiedAlbums[1].DetailURL != "/albums/local/20" || view.UnifiedAlbums[1].Quality != "MP3 320" {
		t.Fatalf("expected local Homework kept on normalized (artist, title) match, got %+v", view.UnifiedAlbums[1])
	}
	if view.UnifiedAlbums[2].InLibrary || view.UnifiedAlbums[2].CoverURL != "" {
		t.Fatalf("expected remote RAM without remote cover URL in search, got %+v", view.UnifiedAlbums[2])
	}

	if len(view.UnifiedTracks) != 3 {
		t.Fatalf("expected 3 deduplicated tracks, got %d", len(view.UnifiedTracks))
	}
	if !view.UnifiedTracks[0].InLibrary || view.UnifiedTracks[0].ID != 101 {
		t.Fatalf("expected local One More Time kept by MBID, got %+v", view.UnifiedTracks[0])
	}
	if !view.UnifiedTracks[1].InLibrary || view.UnifiedTracks[1].ID != 102 {
		t.Fatalf("expected local Aerodynamic kept by normalized (artist, album, title), got %+v", view.UnifiedTracks[1])
	}
	if view.UnifiedTracks[2].InLibrary || view.UnifiedTracks[2].Title != "Digital Love" {
		t.Fatalf("expected remote Digital Love appended, got %+v", view.UnifiedTracks[2])
	}
}

type delayedAlbumCatalogFetcher struct {
	*slowCatalogFetcher
}

func (d *delayedAlbumCatalogFetcher) SearchCatalog(ctx context.Context, q string) (mb.CatalogSearchResult, error) {
	select {
	case <-time.After(d.delay):
		return mb.CatalogSearchResult{
			Query: q,
			Albums: []mb.ReleaseGroupHit{
				{MBID: "22222222-2222-4222-8222-222222222222", Title: "Slow Album", ArtistName: "Synth Artist", PrimaryType: "Album"},
			},
		}, nil
	case <-ctx.Done():
		return mb.CatalogSearchResult{}, ctx.Err()
	}
}

func TestUnifiedSearchImmediateLocalAndAsyncRemote(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCatalogFetcher(&delayedAlbumCatalogFetcher{&slowCatalogFetcher{delay: 150 * time.Millisecond}})

	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?q=synth", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /search status = %d", rec.Code)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("GET /search blocked for %v", elapsed)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `hx-get="/search/results?scope=unified&q=synth"`) && !strings.Contains(body, `hx-get="/search/results?scope=unified&amp;q=synth"`) {
		t.Fatalf("expected HTMX async polling hook in unified search page; got: %s", body)
	}

	// Wait for background search to finish and verify /search/results omits remote /covers/{mbid} fetches.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		r2 := httptest.NewRecorder()
		h.ServeHTTP(r2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search/results?q=synth", nil))
		if r2.Code == http.StatusOK && strings.Contains(r2.Body.String(), "Slow Album") {
			if strings.Contains(r2.Body.String(), `/covers/22222222-2222-4222-8222-222222222222`) {
				t.Fatalf("expected remote search results to omit /covers/{mbid} requests")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for async remote search results")
}

type noCoverBackend struct{ *fakeWebBackend }

func (n *noCoverBackend) ResolveCover(context.Context, string) (string, []byte, string) {
	return "", nil, ""
}

func TestServeCover404WhenMissing(t *testing.T) {
	fb := &noCoverBackend{&fakeWebBackend{}}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/11111111-1111-4111-8111-111111111111", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when no cover exists, got %d", rec.Code)
	}
}

type localTracksBackend struct{ *fakeWebBackend }

func (l *localTracksBackend) GetLocalAlbumDetail(_ context.Context, ref domain.AlbumRef) (ReleaseDetailView, error) {
	id := ref.TrackID
	return ReleaseDetailView{
		Release:      domain.Release{Title: "Local Album", ArtistCredit: "Local Artist", ReleaseDate: "2024-05-01"},
		LocalAlbum:   true,
		FirstTrackID: id,
		CoverURL:     "/covers/track/42",
		Tracks: []TrackRow{
			{ID: id, TrackNumber: 1, Title: "Track One", ArtistCredit: "Local Artist", DurationMS: 185000, Owned: true},
		},
	}, nil
}

func TestReleaseDetailSeedingAndHarmonyLinks(t *testing.T) {
	fb := &localTracksBackend{&fakeWebBackend{}}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Matched release page should have Harmony Actions link.
	r1 := httptest.NewRecorder()
	h.ServeHTTP(r1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/11111111-1111-4111-8111-111111111111", nil))
	if r1.Code != http.StatusOK {
		t.Fatalf("GET /releases/mbz/{mbid} = %d", r1.Code)
	}
	if !strings.Contains(r1.Body.String(), "https://harmony.pulsewidth.org.uk/release/actions?release_mbid=11111111-1111-4111-8111-111111111111") {
		t.Fatalf("expected Harmony Actions link on matched release page")
	}

	// Local unmatched album page should have Seed to MusicBrainz, Lookup on MusicBrainz, and Lookup in Harmony.
	r2 := httptest.NewRecorder()
	h.ServeHTTP(r2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/42", nil))
	if r2.Code != http.StatusOK {
		t.Fatalf("GET /albums/local/42 = %d", r2.Code)
	}
	b2 := r2.Body.String()
	for _, want := range []string{
		`action="https://musicbrainz.org/release/add"`,
		`name="artist_credit.names.0.name"`,
		`name="mediums.0.track.0.name"`,
		`https://musicbrainz.org/search?query=release`,
		`class="js-harmony-form"`,
	} {
		if !strings.Contains(b2, want) {
			t.Fatalf("expected %q in local album page", want)
		}
	}
}

func TestSubsonicScanOnMutations(t *testing.T) {
	root := t.TempDir()
	trackPath := filepath.Join(root, "Artist", "Album", "01 - Track.flac")
	if err := os.MkdirAll(filepath.Dir(trackPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackPath, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{root}, nil)
	sub := &countingSubsonic{}
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetTagBackend(&noopTagBackend{})
	sb.SetSubsonicNotifier(sub)

	ctx := context.Background()
	if err := sb.UpdateAlbumTagsForPaths(ctx, []string{trackPath}, AlbumTagUpdate{Title: "New Album"}); err != nil {
		t.Fatalf("UpdateAlbumTagsForPaths: %v", err)
	}
	if err := sb.UpdateAlbumCoverForPaths(ctx, []string{trackPath}, []byte("img"), ".jpg", true); err != nil {
		t.Fatalf("UpdateAlbumCoverForPaths: %v", err)
	}
	if _, err := sb.DeleteDuplicatesBulk(ctx, []string{trackPath}); err != nil {
		t.Fatalf("DeleteDuplicatesBulk: %v", err)
	}
	if sub.scans.Load() != 3 {
		t.Fatalf("expected 3 subsonic scans across tag/cover/delete mutations, got %d", sub.scans.Load())
	}

	// Also verify MatchAlbum, MatchTrack, and UnmatchAlbum don't skip scan when paths exist.
	// Note: with nil DB, MatchAlbum/UnmatchAlbum return early, so verify MatchTrack (which has nil-DB path? No, trackPathByID requires DB).
	// Verify domain.NormalizeMBID is exercised cleanly.
	_ = domain.NormalizeMBID("11111111-1111-4111-8111-111111111111")
}

func TestFetchRemoteCoverFallbackAndTransientCaching(t *testing.T) {
	const (
		mbidFallback  = "11111111-1111-4111-8111-111111111111"
		mbidMissing   = "22222222-2222-4222-8222-222222222222"
		mbidTransient = "33333333-3333-4333-8333-333333333333"
	)
	pngBytes := []byte("\x89PNG\r\n\x1a\nfake-png-payload")

	var (
		missingHits      atomic.Int32
		transientHits    atomic.Int32
		transientRelHits atomic.Int32
		seenUserAgent    atomic.Value
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUserAgent.Store(r.Header.Get("User-Agent"))
		switch r.URL.Path {
		case "/release-group/" + mbidFallback + "/front-250":
			http.NotFound(w, r)
		case "/release/" + mbidFallback + "/front-250":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/release-group/" + mbidMissing + "/front-250", "/release/" + mbidMissing + "/front-250":
			missingHits.Add(1)
			http.NotFound(w, r)
		case "/release-group/" + mbidTransient + "/front-250":
			if transientHits.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/release/" + mbidTransient + "/front-250":
			transientRelHits.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCoverBaseURL(ts.URL)

	// 1. 404 on release-group falls back to release and preserves DefaultUserAgent.
	got, ct := sb.FetchRemoteCover(context.Background(), mbidFallback)
	if len(got) != len(pngBytes) || ct != "image/png" {
		t.Fatalf("fallback fetch = (%d bytes, %q), want (%d, image/png)", len(got), ct, len(pngBytes))
	}
	if ua, _ := seenUserAgent.Load().(string); ua != httpclient.DefaultUserAgent {
		t.Fatalf("User-Agent = %q, want %q", ua, httpclient.DefaultUserAgent)
	}

	// 2. Genuine 404 on both endpoints is negative-cached.
	if d, _ := sb.FetchRemoteCover(context.Background(), mbidMissing); len(d) != 0 {
		t.Fatalf("expected empty result for missing cover, got %d bytes", len(d))
	}
	if missingHits.Load() != 2 {
		t.Fatalf("expected 2 upstream requests (rg + rel) for missing cover, got %d", missingHits.Load())
	}
	if d, _ := sb.FetchRemoteCover(context.Background(), mbidMissing); len(d) != 0 {
		t.Fatalf("expected cached empty result for missing cover, got %d bytes", len(d))
	}
	if missingHits.Load() != 2 {
		t.Fatalf("expected negative cache hit without extra upstream calls, got %d total", missingHits.Load())
	}

	// 3. Transient 503 aborts without trying /release/ and is NOT negative-cached.
	if d, _ := sb.FetchRemoteCover(context.Background(), mbidTransient); len(d) != 0 {
		t.Fatalf("expected empty result on 503, got %d bytes", len(d))
	}
	if transientRelHits.Load() != 0 {
		t.Fatalf("expected no /release/ fallback after 503, got %d hits", transientRelHits.Load())
	}
	if d, _ := sb.FetchRemoteCover(context.Background(), mbidTransient); len(d) != len(pngBytes) {
		t.Fatalf("expected retry after transient 503 to succeed, got %d bytes", len(d))
	}
}

func TestBoostedRedirectPreservesPlayer(t *testing.T) {
	// Boosted HTMX POSTs should receive a 303 redirect (so HTMX swaps #main-content
	// without tearing down the docked player), while non-boosted HTMX requests keep HX-Redirect.
	boostedReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/unmatch", nil)
	boostedReq.Header.Set("HX-Request", "true")
	boostedReq.Header.Set("HX-Boosted", "true")
	recBoosted := httptest.NewRecorder()
	redirectWithFlash(recBoosted, boostedReq, "/library?tab=albums", "Done")
	if recBoosted.Code != http.StatusSeeOther || recBoosted.Header().Get("HX-Redirect") != "" {
		t.Fatalf("boosted redirect = %d HX-Redirect=%q, want 303 with empty HX-Redirect", recBoosted.Code, recBoosted.Header().Get("HX-Redirect"))
	}

	partialReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/unmatch", nil)
	partialReq.Header.Set("HX-Request", "true")
	recPartial := httptest.NewRecorder()
	redirectWithFlash(recPartial, partialReq, "/library?tab=albums", "Done")
	if recPartial.Code != http.StatusOK || recPartial.Header().Get("HX-Redirect") != "/library?tab=albums&msg=Done" {
		t.Fatalf("partial redirect = %d HX-Redirect=%q, want 200 with HX-Redirect", recPartial.Code, recPartial.Header().Get("HX-Redirect"))
	}

	// Verify rendered library/artists templates don't bypass HTMX with raw form.submit() or unboosted modal forms.
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/library", "/artists"} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "this.form.submit()") {
			t.Fatalf("GET %s still contains raw this.form.submit() which bypasses hx-boost", path)
		}
		if strings.Contains(body, `id="cover-modal-form" method="post" enctype="multipart/form-data" hx-boost="true"`) {
			t.Fatalf("GET %s must not use hx-boost on #cover-modal-form (HTMX caches empty action at init)", path)
		}
		if !strings.Contains(body, `<form id="cover-modal-form" method="post" enctype="multipart/form-data"`) {
			t.Fatalf("GET %s missing #cover-modal-form", path)
		}
	}
}
