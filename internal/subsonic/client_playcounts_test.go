package subsonic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetAlbumPlayCounts(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/getAlbumList2" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.URL.Query().Get("type"); got != "alphabeticalByName" {
			t.Errorf("unexpected type: %s", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subsonic-response": map[string]any{
				"status": "ok",
				"albumList2": map[string]any{
					"album": []map[string]any{
						{"id": "1", "name": "Played Album", "artist": "Artist A", "songCount": 10, "playCount": 42},
						{"id": "2", "name": "Unplayed Album", "artist": "Artist B", "songCount": 8, "playCount": 0},
					},
				},
			},
		})
	}))
	defer ts.Close()

	cli := NewClient(ts.URL, "user", "pass", WithHTTPClient(ts.Client()))
	counts, err := cli.GetAlbumPlayCounts(context.Background(), 1000)
	if err != nil {
		t.Fatalf("GetAlbumPlayCounts: %v", err)
	}
	if got := counts["artist a||played album"]; got != 42 {
		t.Fatalf("expected 42 plays, got %d", got)
	}
	if val, ok := counts["artist b||unplayed album"]; !ok || val != 0 {
		t.Fatalf("expected unplayed album present with 0 plays, got ok=%v val=%d", ok, val)
	}
}
