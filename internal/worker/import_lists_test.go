package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFetchImportListEntriesListenBrainzAndLastFMAndM3U(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lb":
			_, _ = w.Write([]byte(`{"payload":{"listens":[{"track_metadata":{"artist_name":"Boris","track_name":"Pink","additional_info":{"recording_mbid":"11111111-1111-1111-1111-111111111111"}}}]}}`))
		case "/lfm-json":
			_, _ = w.Write([]byte(`{"recenttracks":{"track":[{"name":"Flood","mbid":"","artist":{"#text":"Boris"}}]}}`))
		case "/lfm-rss":
			_, _ = w.Write([]byte(`<rss><channel><item><title>Merzbow - Woodpecker No. 1</title></item></channel></rss>`))
		case "/favs.m3u":
			_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:240,Boredoms - Super Going\n/music/track.flac\n/music/Autechre - Gantz Graf.flac\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	lbEntries, err := FetchImportListEntries(ctx, ImportList{Kind: "listenbrainz", Source: srv.URL + "/lb"}, srv.Client())
	if err != nil || len(lbEntries) != 1 || lbEntries[0].Artist != "Boris" || lbEntries[0].Title != "Pink" {
		t.Fatalf("listenbrainz entries=%+v err=%v", lbEntries, err)
	}

	lfmJSON, err := FetchImportListEntries(ctx, ImportList{Kind: "lastfm", Source: srv.URL + "/lfm-json"}, srv.Client())
	if err != nil || len(lfmJSON) != 1 || lfmJSON[0].Artist != "Boris" || lfmJSON[0].Title != "Flood" {
		t.Fatalf("lastfm json entries=%+v err=%v", lfmJSON, err)
	}

	lfmRSS, err := FetchImportListEntries(ctx, ImportList{Kind: "lastfm", Source: srv.URL + "/lfm-rss"}, srv.Client())
	if err != nil || len(lfmRSS) != 1 || lfmRSS[0].Artist != "Merzbow" || lfmRSS[0].Title != "Woodpecker No. 1" {
		t.Fatalf("lastfm rss entries=%+v err=%v", lfmRSS, err)
	}

	m3uPath := filepath.Join(t.TempDir(), "favs.m3u")
	if err := os.WriteFile(m3uPath, []byte("#EXTM3U\n#EXTINF:240,Boredoms - Super Going\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := FetchImportListEntries(ctx, ImportList{Kind: "m3u", Source: m3uPath}, nil); err == nil {
		t.Fatalf("expected local m3u path to be rejected")
	}
	m3uEntries, err := FetchImportListEntries(ctx, ImportList{Kind: "m3u", Source: srv.URL + "/favs.m3u"}, srv.Client())
	if err != nil || len(m3uEntries) != 2 {
		t.Fatalf("m3u entries=%+v err=%v", m3uEntries, err)
	}
	if m3uEntries[0].Artist != "Boredoms" || m3uEntries[0].Title != "Super Going" {
		t.Fatalf("unexpected first m3u entry: %+v", m3uEntries[0])
	}
	if m3uEntries[1].Artist != "Autechre" || m3uEntries[1].Title != "Gantz Graf" {
		t.Fatalf("unexpected second m3u entry: %+v", m3uEntries[1])
	}
}

func TestImportListSSRFBypassAndErrorEnvelopes(t *testing.T) {
	ctx := context.Background()
	// Non-empty BaseURL must NOT allow loopback Source URL to bypass NewSafeClient.
	_, err := FetchImportListEntries(ctx, ImportList{
		Kind:    "listenbrainz",
		BaseURL: "https://listenbrainz.example.org",
		Source:  "http://127.0.0.1:9999/1/user/alice/listens",
	}, nil)
	if err == nil {
		t.Fatal("expected loopback ListenBrainz Source URL to be blocked even when BaseURL is set")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/err-json":
			_, _ = w.Write([]byte(`{"error":{"type":"DataException","message":"no data","code":800}}`))
		case "/html-200":
			_, _ = w.Write([]byte(`<html><body>Not Found</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []ImportList{
		{Kind: "listenbrainz", Source: srv.URL + "/err-json"},
		{Kind: "listenbrainz", Source: srv.URL + "/html-200"},
		{Kind: "lastfm", Source: srv.URL + "/err-json"},
		{Kind: "lastfm", Source: srv.URL + "/html-200"},
		{Kind: "deezer", Source: "https://api.deezer.com/playlist/12345/tracks"},
	} {
		if tc.Kind == "deezer" {
			if _, err := parseDeezerPlaylistJSON([]byte(`{"error":{"message":"quota"}}`)); err == nil {
				t.Fatal("expected Deezer error envelope to fail")
			}
			continue
		}
		if _, err := FetchImportListEntries(ctx, tc, srv.Client()); err == nil {
			t.Fatalf("expected error for %+v", tc)
		}
	}
}

func TestImportListPaginationAndMappings(t *testing.T) {
	ctx := context.Background()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lb":
			if r.URL.Query().Get("max_ts") == "100" {
				_, _ = w.Write([]byte(`{"payload":{"listens":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"payload":{"listens":[{"listened_at":100,"track_metadata":{"artist_name":"A","track_name":"T1","mbid_mapping":{"recording_mbid":"22222222-2222-4222-8222-222222222222"}}}]}}`))
		case "/lfm":
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`{"recenttracks":{"@attr":{"page":"2","totalPages":"2"},"track":[{"name":"Page2","artist":{"#text":"A2"}}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"recenttracks":{"@attr":{"page":"1","totalPages":"2"},"track":[{"name":"NowPlaying","@attr":{"nowplaying":"true"},"artist":{"#text":"NP"}},{"name":"Page1","artist":{"#text":"A1"}}]}}`))
		case "/dz1":
			_, _ = w.Write([]byte(`{"data":[{"title":"D1","artist":{"name":"DA1"}}],"next":"` + srv.URL + `/dz2"}`))
		case "/dz2":
			_, _ = w.Write([]byte(`{"data":[{"title":"D2","artist":{"name":"DA2"}}]}`))
		case "/yt":
			_, _ = w.Write([]byte(`<html><script>var ytInitialData = {"header":{"title":{"runs":[{"text":"Noise Header"}]}},"contents":{"playlist":{"items":[{"musicResponsiveListItemRenderer":{"flexColumns":[{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":"Real Song"}]}}},{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":"Real Artist"}]}}}]}}]}}};</script></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	lb, err := FetchImportListEntries(ctx, ImportList{Kind: "listenbrainz", Source: srv.URL + "/lb"}, srv.Client())
	if err != nil || len(lb) != 1 || lb[0].RecordingMBID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("ListenBrainz mbid_mapping/pagination = (%+v, %v)", lb, err)
	}

	lfm, err := FetchImportListEntries(ctx, ImportList{Kind: "lastfm", Source: srv.URL + "/lfm"}, srv.Client())
	if err != nil || len(lfm) != 2 || lfm[0].Title != "Page1" || lfm[1].Title != "Page2" {
		t.Fatalf("Last.fm nowplaying/pagination = (%+v, %v)", lfm, err)
	}

	dz, err := fetchDeezerEntries(ctx, srv.Client(), srv.URL+"/dz1")
	if err != nil || len(dz) != 2 || dz[0].Title != "D1" || dz[1].Title != "D2" {
		t.Fatalf("Deezer pagination = (%+v, %v)", dz, err)
	}

	yt, err := FetchImportListEntries(ctx, ImportList{Kind: "ytmusic", Source: srv.URL + "/yt"}, srv.Client())
	if err != nil || len(yt) != 1 || yt[0].Artist != "Real Artist" || yt[0].Title != "Real Song" {
		t.Fatalf("YTMusic ytInitialData = (%+v, %v)", yt, err)
	}
}
