package subsonic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreatePlaylistAndSearch3All(t *testing.T) {
	var gotSongIDs []string
	var gotName string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/rest/search3":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "ok",
					"searchResult3": map[string]any{
						"artist": []map[string]any{{"id": "ar-1", "name": "Boris", "albumCount": 12}},
						"album":  []map[string]any{{"id": "al-1", "name": "Pink", "artist": "Boris", "artistId": "ar-1", "songCount": 11}},
					},
				},
			})
		case "/rest/createPlaylist":
			gotName = q.Get("name")
			gotSongIDs = q["songId"]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status":   "ok",
					"playlist": map[string]any{"id": "pl-99"},
				},
			})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "u", "p")
	res, err := c.Search3All(context.Background(), "Boris", 5, 5, 0)
	if err != nil {
		t.Fatalf("Search3All err: %v", err)
	}
	if len(res.Artists) != 1 || res.Artists[0].ID != "ar-1" || len(res.Albums) != 1 || res.Albums[0].ID != "al-1" {
		t.Fatalf("unexpected Search3All result: %+v", res)
	}

	plID, err := c.CreatePlaylist(context.Background(), "Fuzz", []string{"s1", "s2"})
	if err != nil {
		t.Fatalf("CreatePlaylist err: %v", err)
	}
	if plID != "pl-99" || gotName != "Fuzz" || len(gotSongIDs) != 2 || gotSongIDs[0] != "s1" || gotSongIDs[1] != "s2" {
		t.Fatalf("createPlaylist got id=%q name=%q songIds=%v", plID, gotName, gotSongIDs)
	}
}

func TestGetStarred2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/getStarred2" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subsonic-response": map[string]any{
				"status": "ok",
				"starred2": map[string]any{
					"song": []map[string]any{
						{"id": "s-1", "title": "Farewell", "artist": "Boris", "album": "Pink", "path": "/music/Boris/Pink/01 Farewell.mp3"},
					},
				},
			},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "u", "p")
	res, err := c.GetStarred2(context.Background())
	if err != nil {
		t.Fatalf("GetStarred2 err: %v", err)
	}
	if len(res.Songs) != 1 || res.Songs[0].Title != "Farewell" || res.Songs[0].Artist != "Boris" {
		t.Fatalf("unexpected GetStarred2 result: %+v", res)
	}
}

func TestSubsonicEmptyResponseAndTimedScanCooldownAndLargePlaylistPOST(t *testing.T) {
	var sawPOST bool
	var postCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/ping":
			_, _ = w.Write([]byte(`{}`))
		case "/rest/startScan":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		case "/rest/createPlaylist":
			if r.Method == http.MethodPost {
				sawPOST = true
				_ = r.ParseForm()
				postCount = len(r.Form["songId"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status":   "ok",
					"playlist": map[string]any{"id": "pl-big"},
				},
			})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "u", "p")
	if err := c.Ping(context.Background()); err == nil {
		t.Fatalf("expected empty subsonic-response to return error")
	}

	if _, err := c.StartScan(context.Background()); !errors.Is(err, ErrScanUnsupported) {
		t.Fatalf("expected ErrScanUnsupported on 404, got %v", err)
	}
	if !c.IsScanUnsupported() {
		t.Fatalf("expected IsScanUnsupported=true during cooldown")
	}

	ids := make([]string, 55)
	for i := range ids {
		ids[i] = "s1"
	}
	if _, err := c.CreatePlaylist(context.Background(), "Large", ids); err != nil {
		t.Fatalf("CreatePlaylist(large): %v", err)
	}
	if !sawPOST || postCount != 55 {
		t.Fatalf("expected POST form with 55 songId entries, got sawPOST=%v postCount=%d", sawPOST, postCount)
	}
}
