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
