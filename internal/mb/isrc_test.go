package mb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/time/rate"
)

func TestLookupISRC(t *testing.T) {
	var gotPath, gotInc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotInc = r.URL.Query().Get("inc")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/isrc/USRC17607839" {
			// Exact shape verified against live musicbrainz.org/ws/2/isrc/USRC17607839?inc=artist-credits&fmt=json.
			_, _ = w.Write([]byte(`{"isrc":"USRC17607839","recordings":[{"video":false,"length":183600,"title":"Crazy Eyes","artist-credit":[{"name":"Daryl Hall & John Oates","joinphrase":"","artist":{"id":"debabff3-2559-46e5-862d-ef2a906d7010","name":"Daryl Hall & John Oates"}}],"id":"b6ba6e05-53b2-435a-939d-1033cf61bde6"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Not Found"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 1)))

	// Valid ISRC with hyphens normalizes cleanly.
	hits, err := cli.LookupISRC(context.Background(), "us-rc1-76-07839")
	if err != nil {
		t.Fatalf("LookupISRC err: %v", err)
	}
	if gotPath != "/isrc/USRC17607839" || gotInc != "artist-credits" {
		t.Fatalf("got path=%q inc=%q, want /isrc/USRC17607839 artist-credits", gotPath, gotInc)
	}
	if len(hits) != 1 || hits[0].MBID != "b6ba6e05-53b2-435a-939d-1033cf61bde6" || hits[0].Title != "Crazy Eyes" || hits[0].DurationMS != 183600 {
		t.Fatalf("unexpected hits: %+v", hits)
	}

	// 404 propagates as *APIError with StatusCode 404.
	_, err = cli.LookupISRC(context.Background(), "ZZZ999999999")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 APIError, got %v", err)
	}
}
