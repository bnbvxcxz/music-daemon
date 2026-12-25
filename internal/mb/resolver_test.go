package mb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func newTestClient(srv *httptest.Server) *Client {
	return NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 100)),
		WithBusyBackoff(time.Millisecond),
	)
}

func TestSearchArtistsByTagAndCache(t *testing.T) {
	var hits atomic.Int32
	var gotQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotQuery = r.URL.Query().Get("query")
		_, _ = w.Write([]byte(`{
			"count": 3,
			"artists": [
				{"id": "89AD4AC3-39F7-470E-963A-56509C546377", "name": "Various Artists"},
				{"id": "125ec42a-7229-4250-afc5-e057484327fe", "name": "[unknown]"},
				{"id": "41b397f7-f5a3-4b92-8e56-6f7a716d7c1b", "name": "Susumu Hirasawa"}
			]
		}`))
	}))
	defer srv.Close()

	client := newTestClient(srv)
	ctx := context.Background()

	res1, err := client.SearchArtistsByTag(ctx, `  "synth" pop `, 200, -5)
	if err != nil {
		t.Fatalf("SearchArtistsByTag error: %v", err)
	}
	if gotQuery != `tag:"\"synth\" pop"` {
		t.Fatalf("lucene query = %q, want escaped tag query", gotQuery)
	}
	if res1.Total != 3 || res1.NextOffset != 3 || len(res1.Artists) != 1 {
		t.Fatalf("unexpected search result: %+v", res1)
	}
	if res1.Artists[0].Name != "Susumu Hirasawa" {
		t.Fatalf("artist = %+v, want Susumu Hirasawa", res1.Artists[0])
	}

	// Second call with identical normalized args must hit the in-memory cache.
	res2, err := client.SearchArtistsByTag(ctx, `"SYNTH" POP`, 100, 0)
	if err != nil {
		t.Fatalf("cached SearchArtistsByTag error: %v", err)
	}
	if hits.Load() != 1 || len(res2.Artists) != 1 {
		t.Fatalf("hits = %d, want 1 (cache hit)", hits.Load())
	}
}

func TestFindTrackReleaseGroup(t *testing.T) {
	const artistMBID = "41b397f7-f5a3-4b92-8e56-6f7a716d7c1b"
	const targetRG = "11111111-1111-1111-1111-111111111111"
	const earlierCompRG = "22222222-2222-2222-2222-222222222222"

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{
			"recordings": [
				{
					"title": "Forces",
					"releases": [
						{
							"id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
							"date": "1997-01-01",
							"artist-credit": [{"artist": {"id": "89ad4ac3-39f7-470e-963a-56509c546377", "name": "Various Artists"}}],
							"release-group": {"id": "` + earlierCompRG + `", "title": "Anime Hits 1997"}
						},
						{
							"id": "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
							"date": "1997-11-06",
							"artist-credit": [{"artist": {"id": "` + artistMBID + `", "name": "Susumu Hirasawa"}}],
							"release-group": {"id": "` + targetRG + `", "title": "BERSERK Original Soundtrack"}
						}
					]
				}
			]
		}`))
	}))
	defer srv.Close()

	client := newTestClient(srv)
	rg, err := client.FindTrackReleaseGroup(context.Background(), artistMBID, "Forces", "Berserk Original Soundtrack")
	if err != nil {
		t.Fatalf("FindTrackReleaseGroup error: %v", err)
	}
	if rg != targetRG {
		t.Fatalf("release group = %q, want %q", rg, targetRG)
	}

	// Verify cache hit on repeated lookup.
	rg2, err := client.FindTrackReleaseGroup(context.Background(), artistMBID, "forces", "berserk original soundtrack")
	if err != nil || rg2 != targetRG || hits.Load() != 1 {
		t.Fatalf("cached lookup = (%q, %v, hits=%d)", rg2, err, hits.Load())
	}
}

func TestGetReleasePseudoAliasesAndVariousArtistsCredits(t *testing.T) {
	const releaseMBID = "aaaaaaaa-0000-0000-0000-000000000001"
	const pseudoMBID = "bbbbbbbb-0000-0000-0000-000000000002"
	const rgMBID = "cccccccc-0000-0000-0000-000000000003"

	var gotInc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release/" + releaseMBID:
			gotInc = r.URL.Query().Get("inc")
			_, _ = w.Write([]byte(`{
				"id": "` + releaseMBID + `",
				"title": "NieR:Automata Original Soundtrack",
				"status": "Official",
				"date": "2017-03-29",
				"country": "JP",
				"artist-credit": [{"name": "Various Artists", "artist": {"id": "89ad4ac3-39f7-470e-963a-56509c546377", "name": "Various Artists"}}],
				"release-group": {"id": "` + rgMBID + `", "title": "NieR:Automata Original Soundtrack"},
				"label-info": [{"catalog-number": "SQEX-10589~91", "label": {"id": "l1", "name": "Square Enix Music"}}],
				"relations": [
					{
						"type": "transl-tracklisting",
						"target-type": "release",
						"release": {"id": "` + pseudoMBID + `", "title": "NieR:Automata OST (romanized)", "status": "Pseudo-Release"}
					}
				],
				"media": [
					{
						"position": 1,
						"format": "CD",
						"tracks": [
							{
								"position": 1,
								"title": "遺サレタ場所／斜光",
								"length": 245000,
								"artist-credit": [{"name": "Keiichi Okabe", "artist": {"id": "11111111-aaaa-aaaa-aaaa-111111111111", "name": "Keiichi Okabe"}}],
								"recording": {"id": "rec-1", "title": "遺サレタ場所／斜光"}
							},
							{
								"position": 2,
								"title": "Weight of the World",
								"length": 345000,
								"recording": {
									"id": "rec-2",
									"title": "Weight of the World",
									"artist-credit": [
										{"name": "Keigo Hoashi", "joinphrase": " feat. ", "artist": {"id": "22222222-aaaa-aaaa-aaaa-222222222222", "name": "Keigo Hoashi"}},
										{"name": "J'Nique Nicole", "artist": {"id": "33333333-aaaa-aaaa-aaaa-333333333333", "name": "J'Nique Nicole"}}
									]
								}
							}
						]
					}
				]
			}`))
		case "/release/" + pseudoMBID:
			_, _ = w.Write([]byte(`{
				"id": "` + pseudoMBID + `",
				"status": "Pseudo-Release",
				"media": [
					{
						"position": 1,
						"tracks": [
							{"position": 1, "title": "City Ruins - Rays of Light"},
							{"position": 2, "title": "Weight of the World"}
						]
					}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newTestClient(srv)
	rel, err := client.GetRelease(context.Background(), releaseMBID)
	if err != nil {
		t.Fatalf("GetRelease error: %v", err)
	}
	if gotInc != releaseIncludes {
		t.Fatalf("inc = %q, want %q", gotInc, releaseIncludes)
	}
	if rel.PseudoReleaseMBID != pseudoMBID {
		t.Fatalf("PseudoReleaseMBID = %q, want %q", rel.PseudoReleaseMBID, pseudoMBID)
	}
	if rel.CatalogNumber != "SQEX-10589~91" || rel.Label != "Square Enix Music" {
		t.Fatalf("label info = (%q, %q)", rel.CatalogNumber, rel.Label)
	}
	if len(rel.Tracks) != 2 {
		t.Fatalf("len(Tracks) = %d, want 2", len(rel.Tracks))
	}

	// Track 1: track-level artist credit preserved + romanized alias attached.
	t1 := rel.Tracks[0]
	if t1.ArtistCredit != "Keiichi Okabe" {
		t.Fatalf("track 1 ArtistCredit = %q, want Keiichi Okabe", t1.ArtistCredit)
	}
	if len(t1.Aliases) != 1 || t1.Aliases[0] != "City Ruins - Rays of Light" {
		t.Fatalf("track 1 Aliases = %v, want [City Ruins - Rays of Light]", t1.Aliases)
	}

	// Track 2: recording-level artist credit preserved when track credit omitted; identical alias deduplicated.
	t2 := rel.Tracks[1]
	if t2.ArtistCredit != "Keigo Hoashi feat. J'Nique Nicole" {
		t.Fatalf("track 2 ArtistCredit = %q", t2.ArtistCredit)
	}
	if len(t2.Aliases) != 0 {
		t.Fatalf("track 2 Aliases = %v, want empty when pseudo title matches canonical title", t2.Aliases)
	}
}

func TestSelectBestReleaseDeterministicTieBreaker(t *testing.T) {
	candidates := []domain.Release{
		{MBID: "5", Status: "Pseudo-Release", Country: "JP", Format: "Digital Media", ReleaseDate: "2020-01-01"},
		{MBID: "4", Status: "Official", Country: "GB", Format: "Digital Media", ReleaseDate: "2020-01-01"},
		{MBID: "3", Status: "Official", Country: "US", Format: "Digital Media", ReleaseDate: "2019-01-01"},
		{MBID: "2", Status: "Official", Country: "JP", Format: "CD", ReleaseDate: "2020-01-01"},
		{MBID: "1", Status: "Official", Country: "JP", Format: "Digital Media", ReleaseDate: "2021-01-01"},
		{MBID: "0", Status: "Official", Country: "JP", Format: "Digital Media", ReleaseDate: "2021-01-01"},
	}

	best, ok := SelectBestRelease(candidates)
	if !ok {
		t.Fatal("SelectBestRelease returned ok=false")
	}
	// Official + JP + Digital Media beats US/GB/CD/Pseudo-Release; MBID "0" breaks final tie with "1".
	if best.MBID != "0" {
		t.Fatalf("best.MBID = %q, want \"0\"", best.MBID)
	}
}

func TestResolveBestReleaseEndToEnd(t *testing.T) {
	const rgMBID = "cccccccc-0000-0000-0000-000000000003"
	const usCD = "dddddddd-0000-0000-0000-000000000004"
	const jpDigital = "eeeeeeee-0000-0000-0000-000000000005"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release":
			_, _ = w.Write([]byte(`{
				"releases": [
					{"id": "` + usCD + `", "status": "Official", "country": "US", "date": "2020-01-01", "media": [{"format": "CD"}]},
					{"id": "` + jpDigital + `", "status": "Official", "country": "JP", "date": "2020-02-01", "media": [{"format": "Digital Media"}]}
				]
			}`))
		case "/release/" + jpDigital:
			_, _ = w.Write([]byte(`{
				"id": "` + jpDigital + `",
				"title": "Test Album",
				"status": "Official",
				"country": "JP",
				"date": "2020-02-01",
				"artist-credit": [{"name": "Artist", "artist": {"id": "a1", "name": "Artist"}}],
				"release-group": {"id": "` + rgMBID + `", "title": "Test Album"},
				"media": [{"position": 1, "format": "Digital Media", "tracks": [{"position": 1, "title": "Track One"}]}]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rel, err := newTestClient(srv).ResolveBestRelease(context.Background(), rgMBID)
	if err != nil {
		t.Fatalf("ResolveBestRelease error: %v", err)
	}
	if rel.MBID != jpDigital {
		t.Fatalf("resolved MBID = %q, want %q", rel.MBID, jpDigital)
	}
	if len(rel.Tracks) != 1 || rel.Tracks[0].Title != "Track One" {
		t.Fatalf("unexpected tracks: %+v", rel.Tracks)
	}
}

func TestMBAuditRound2Hardening(t *testing.T) {
	// 1. escapeLucenePhrase escapes backslash before quote.
	if got := escapeLucenePhrase(`a\b"c`); got != `a\\b\"c` {
		t.Fatalf("escapeLucenePhrase = %q", got)
	}

	// 2. isFieldedLuceneQuery anchors field prefixes.
	if isFieldedLuceneQuery("fooartist:bar") {
		t.Fatal("expected fooartist:bar not to be treated as fielded Lucene query")
	}
	if !isFieldedLuceneQuery(`artist:"Boris"`) {
		t.Fatal(`expected artist:"Boris" to be treated as fielded Lucene query`)
	}

	// 3. normReleaseMatchText preserves NFC non-ASCII letters and numbers.
	if got := normReleaseMatchText("Bj\u006f\u0308rk - Homogenic"); got != "björk homogenic" {
		t.Fatalf("normReleaseMatchText = %q", got)
	}
	if got := normalizeForMatch("!!!"); got != "!!!" {
		t.Fatalf("normalizeForMatch punctuation fallback = %q, want !!!", got)
	}

	// 4. SelectBestRelease ranks non-empty media & durations ahead of stubs.
	stub := domain.Release{MBID: "11111111-1111-4111-8111-111111111111", Status: "Official", Country: "JP", Format: "Digital Media"}
	complete := domain.Release{
		MBID: "22222222-2222-4222-8222-222222222222", Status: "Official", Country: "US", Format: "CD",
		Tracks: []domain.TrackManifest{{Position: 1, Title: "T1", DurationMS: 180000}},
	}
	best, ok := SelectBestRelease([]domain.Release{stub, complete})
	if !ok || best.MBID != complete.MBID {
		t.Fatalf("SelectBestRelease picked %q, want complete %q", best.MBID, complete.MBID)
	}

	// 5. findTranslTracklistingID filters direction and prefers Latn/eng.
	rels := []mbReleaseRelation{
		{Type: "transl-tracklisting", Direction: "backward", Release: &struct {
			ID                 string `json:"id"`
			Title              string `json:"title"`
			Status             string `json:"status"`
			TextRepresentation *struct {
				Script   string `json:"script"`
				Language string `json:"language"`
			} `json:"text-representation"`
		}{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}},
		{Type: "transl-tracklisting", Direction: "forward", Release: &struct {
			ID                 string `json:"id"`
			Title              string `json:"title"`
			Status             string `json:"status"`
			TextRepresentation *struct {
				Script   string `json:"script"`
				Language string `json:"language"`
			} `json:"text-representation"`
		}{
			ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
			TextRepresentation: &struct {
				Script   string `json:"script"`
				Language string `json:"language"`
			}{Script: "Latn", Language: "eng"},
		}},
	}
	if got := findTranslTracklistingID(rels, "cccccccc-cccc-4ccc-8ccc-cccccccccccc"); got != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
		t.Fatalf("findTranslTracklistingID = %q", got)
	}

	// 6. GetRelease ignores optional transl-tracklisting fetch error; 429 counts toward outage; GetLabelProfile flags release error.
	mainRel := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	pseudoRel := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	lblMBID := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release/" + mainRel:
			_, _ = w.Write([]byte(`{"id":"` + mainRel + `","title":"Main","relations":[{"type":"transl-tracklisting","direction":"forward","release":{"id":"` + pseudoRel + `"}}],"media":[{"position":1,"format":"CD","tracks":[{"position":1,"title":"T1"}]}]}`))
		case "/release/" + pseudoRel:
			w.WriteHeader(http.StatusNotFound)
		case "/label/" + lblMBID:
			_, _ = w.Write([]byte(`{"id":"` + lblMBID + `","name":"Test Label"}`))
		case "/release":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := newTestClient(srv)
	rel, err := cli.GetRelease(context.Background(), mainRel)
	if err != nil || rel.MBID != mainRel {
		t.Fatalf("GetRelease with failing pseudo-release = (%+v, %v)", rel, err)
	}

	prof, err := cli.GetLabelProfile(context.Background(), lblMBID)
	if err != nil || prof.ReleaseFetchError == "" {
		t.Fatalf("GetLabelProfile expected ReleaseFetchError, got prof=%+v err=%v", prof, err)
	}

	// 7. recordFailure treats 429 alongside 5xx.
	cli.outageThreshold = 2
	cli.outagePause = time.Minute
	cli.recordFailure(&APIError{StatusCode: http.StatusTooManyRequests})
	cli.recordFailure(&APIError{StatusCode: http.StatusTooManyRequests})
	if err := cli.checkOutage(); !errors.Is(err, ErrUpstreamPaused) {
		t.Fatalf("expected 429 to trip outage pause, got %v", err)
	}
}
