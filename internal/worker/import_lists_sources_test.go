package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestExpandedImportListParsers(t *testing.T) {
	deezerJSON := `{"data":[{"title":"Song One","artist":{"name":"Artist A"}},{"title":"Song Two","artist":{"name":"Artist B"}}]}`
	dz, err := parseDeezerPlaylistJSON([]byte(deezerJSON))
	if err != nil || len(dz) != 2 || dz[0].Artist != "Artist A" || dz[0].Title != "Song One" {
		t.Fatalf("parseDeezerPlaylistJSON = (%+v, %v)", dz, err)
	}

	spotifyHTML := `<html><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{"trackList":[{"title":"Track X","subtitle":"Artist X"}]}}}}}}</script></html>`
	sp, err := parseSpotifyEmbedHTML([]byte(spotifyHTML))
	if err != nil || len(sp) != 1 || sp[0].Artist != "Artist X" || sp[0].Title != "Track X" {
		t.Fatalf("parseSpotifyEmbedHTML = (%+v, %v)", sp, err)
	}

	ytJSON := `{"entries":[{"title":"Artist Y - Track Y","track":"Track Y","artist":"Artist Y"}]}`
	yt, err := parseYTMusicPlaylistHTML([]byte(ytJSON))
	if err != nil || len(yt) != 1 || yt[0].Artist != "Artist Y" || yt[0].Title != "Track Y" {
		t.Fatalf("parseYTMusicPlaylistHTML = (%+v, %v)", yt, err)
	}
}

func TestAdditionalSourceAdapters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/search/results":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"fileName": "track.flac", "fileUrl": "http://" + r.Host + "/dl/track.flac", "fileSize": 100},
			})
		case "/api/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tracks": []map[string]any{
					{"id": "td1", "download_url": "http://" + r.Host + "/dl/track.flac", "duration_ms": 180000},
				},
				"data": []map[string]any{
					{"id": 42, "download_url": "http://" + r.Host + "/dl/track.flac", "duration": 180},
				},
			})
		case "/dl/track.flac":
			_, _ = w.Write([]byte("fLaCtestpayload"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmp := t.TempDir()
	req := SourceRequest{ArtistName: "Artist", Title: "Track"}

	sources := []Source{
		&QBittorrentSource{BaseURL: srv.URL, Client: srv.Client()},
		&TidarrSource{BaseURL: srv.URL, Client: srv.Client()},
		&DeemixSource{BaseURL: srv.URL, Client: srv.Client()},
	}
	for _, src := range sources {
		cands, err := src.Search(context.Background(), req)
		if err != nil || len(cands) != 1 {
			t.Fatalf("%s Search = (%+v, %v)", src.Name(), cands, err)
		}
		art, err := src.Fetch(context.Background(), cands[0], tmp)
		if err != nil {
			t.Fatalf("%s Fetch err: %v", src.Name(), err)
		}
		if _, statErr := os.Stat(art.StagedPath); statErr != nil || filepath.Dir(art.StagedPath) != tmp {
			t.Fatalf("%s staged file missing: %+v (%v)", src.Name(), art, statErr)
		}
	}
}
