package mb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/time/rate"
)

func TestGetArtistProfileSortNameAndCJKAliases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/artist/11111111-1111-4111-8111-111111111111" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "11111111-1111-4111-8111-111111111111",
			"name": "矢野顕子",
			"sort-name": "Yano, Akiko",
			"type": "Person",
			"country": "JP",
			"aliases": [
				{"name": "Akiko Yano", "sort-name": "Yano, Akiko", "locale": "en", "primary": true},
				{"name": "矢野顕子", "sort-name": "Yano, Akiko", "locale": "ja", "primary": true}
			],
			"genres": [{"name": "pop", "count": 5}],
			"tags": [{"name": "Pop", "count": 4}, {"name": "city pop", "count": 3}]
		}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithUserAgent("test-agent/1.0"), WithRateLimiter(rate.NewLimiter(1000, 100)))
	prof, err := cli.GetArtistProfile(context.Background(), "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatalf("GetArtistProfile error: %v", err)
	}
	if prof.SortName != "Yano, Akiko" {
		t.Fatalf("expected SortName 'Yano, Akiko', got %q", prof.SortName)
	}
	if len(prof.Genres) != 1 || len(prof.Tags) != 1 || prof.Tags[0] != "city pop" {
		t.Fatalf("expected deduplicated genres/tags, got genres=%v tags=%v", prof.Genres, prof.Tags)
	}
	foundAkiko := false
	for _, a := range prof.AliasEntries {
		if a.Name == "Akiko Yano" {
			foundAkiko = true
			break
		}
	}
	if !foundAkiko {
		t.Fatalf("expected inverted/aliased entry 'Akiko Yano' in %+v", prof.AliasEntries)
	}
}

func TestGetRecordingAndNotFoundError(t *testing.T) {
	recID := "22222222-2222-4222-8222-222222222222"
	missID := "33333333-3333-4333-8333-333333333333"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/recording/" + recID:
			_, _ = w.Write([]byte(`{
				"id": "` + recID + `",
				"title": "Tong Poo",
				"length": 376000,
				"artist-credit": [{"name": "Yellow Magic Orchestra", "artist": {"id": "44444444-4444-4444-8444-444444444444", "name": "Yellow Magic Orchestra"}}]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not Found"}`))
		}
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithUserAgent("test-agent/1.0"), WithRateLimiter(rate.NewLimiter(1000, 100)))
	tm, err := cli.GetRecording(context.Background(), recID)
	if err != nil {
		t.Fatalf("GetRecording error: %v", err)
	}
	if tm.Title != "Tong Poo" || tm.ArtistCredit != "Yellow Magic Orchestra" || tm.DurationMS != 376000 {
		t.Fatalf("unexpected GetRecording result: %+v", tm)
	}
	_, err = cli.GetRecording(context.Background(), missID)
	if err == nil {
		t.Fatal("expected 404 error for missing recording")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected *APIError 404, got %T (%v)", err, err)
	}
}

func TestGetArtistBasicOmitsReleaseGroups(t *testing.T) {
	const artistID = "11111111-1111-4111-8111-111111111111"
	var gotIncs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIncs = append(gotIncs, r.URL.Query().Get("inc"))
		_, _ = w.Write([]byte(`{"id":"` + artistID + `","name":"Test Artist","type":"Person","country":"JP"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 1)))

	basic, err := cli.GetArtistBasic(context.Background(), artistID)
	if err != nil {
		t.Fatalf("GetArtistBasic error: %v", err)
	}
	if basic.Name != "Test Artist" {
		t.Fatalf("basic.Name = %q, want Test Artist", basic.Name)
	}
	full, err := cli.GetArtistProfile(context.Background(), artistID)
	if err != nil {
		t.Fatalf("GetArtistProfile error: %v", err)
	}
	if full.Name != "Test Artist" {
		t.Fatalf("full.Name = %q, want Test Artist", full.Name)
	}
	if len(gotIncs) != 2 {
		t.Fatalf("expected 2 requests, got %d (%v)", len(gotIncs), gotIncs)
	}
	if strings.Contains(gotIncs[0], "release-groups") {
		t.Fatalf("GetArtistBasic inc must omit release-groups, got %q", gotIncs[0])
	}
	if !strings.Contains(gotIncs[1], "release-groups") {
		t.Fatalf("GetArtistProfile inc must retain release-groups, got %q", gotIncs[1])
	}
}
