package mb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetLabelProfileAndArtistExternalLinks(t *testing.T) {
	const artistMBID = "11111111-1111-4111-8111-111111111111"
	const labelMBID = "22222222-2222-4222-8222-222222222222"
	const relMBID = "33333333-3333-4333-8333-333333333333"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artist/" + artistMBID:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   artistMBID,
				"name": "Test Artist",
				"relations": []map[string]any{
					{"type": "bandcamp", "url": map[string]string{"resource": "https://testartist.bandcamp.com"}},
					{"type": "discogs", "url": map[string]string{"resource": "https://www.discogs.com/artist/12345"}},
					{"type": "official homepage", "url": map[string]string{"resource": "https://example.org"}},
				},
			})
		case "/label/" + labelMBID:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      labelMBID,
				"name":    "Warp Records",
				"type":    "Original Production",
				"country": "GB",
				"relations": []map[string]any{
					{"type": "official site", "url": map[string]string{"resource": "https://warp.net"}},
				},
			})
		case "/release":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"releases": []map[string]any{
					{
						"id":    relMBID,
						"title": "Selected Ambient Works",
						"date":  "1994-03-07",
						"artist-credit": []map[string]any{
							{"name": "Aphex Twin", "artist": map[string]string{"id": artistMBID, "name": "Aphex Twin"}},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL))

	ap, err := c.GetArtistProfile(context.Background(), artistMBID)
	if err != nil {
		t.Fatalf("GetArtistProfile: %v", err)
	}
	if len(ap.Links) != 3 {
		t.Fatalf("expected 3 external links, got %d (%+v)", len(ap.Links), ap.Links)
	}

	lp, err := c.GetLabelProfile(context.Background(), labelMBID)
	if err != nil {
		t.Fatalf("GetLabelProfile: %v", err)
	}
	if lp.Name != "Warp Records" {
		t.Fatalf("label name = %q, want Warp Records", lp.Name)
	}
	if len(lp.Releases) != 1 || lp.Releases[0].LabelMBID != labelMBID {
		t.Fatalf("unexpected label releases: %+v", lp.Releases)
	}
}
