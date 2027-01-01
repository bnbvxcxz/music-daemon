package mb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"golang.org/x/time/rate"
)

func TestCacheTTLExpirationAndLRUEviction(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	c := NewCache[string, string](time.Minute, 2, clock)
	c.Set("a", "alpha")
	c.Set("b", "bravo")

	// Touch "a" so "b" becomes the least-recently-used entry.
	if val, ok := c.Get("a"); !ok || val != "alpha" {
		t.Fatalf("Get(a) = (%q, %v), want (alpha, true)", val, ok)
	}

	c.Set("c", "charlie")
	if _, ok := c.Get("b"); ok {
		t.Fatal("expected LRU entry b to be evicted")
	}
	if _, ok := c.Get("a"); !ok {
		t.Fatal("expected recently used entry a to remain")
	}

	// Advance past TTL and confirm expiration.
	now = now.Add(61 * time.Second)
	if _, ok := c.Get("a"); ok {
		t.Fatal("expected entry a to expire after TTL")
	}
}

func TestClientRateLimitEnforced(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"name":"Susumu Hirasawa"}`))
	}))
	defer srv.Close()

	// Default limiter is 1100ms spacing with burst 1: 3 concurrent calls must span >= 2.0s.
	client := NewClient(WithBaseURL(srv.URL))
	start := time.Now()

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var out map[string]any
			errs <- client.getJSON(context.Background(), fmt.Sprintf("/artist/41b397f7-f5a3-4b92-8e56-6f7a716d7c1%d", idx), nil, &out)
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}
	if elapsed := time.Since(start); elapsed < 2000*time.Millisecond {
		t.Fatalf("3 requests completed in %v, expected >= 2.0s under 1100ms limiter", elapsed)
	}
}

func TestClient503BusyBackoffAndOutagePause(t *testing.T) {
	var busyAttempts atomic.Int32
	var gotUA, gotFmt string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotFmt = r.URL.Query().Get("fmt")

		switch r.URL.Path {
		case "/artist/busy":
			if busyAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("busy"))
				return
			}
			_, _ = w.Write([]byte(`{"name":"Keiichi Okabe"}`))
		case "/artist/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("not found"))
		case "/artist/err":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
		default:
			_, _ = w.Write([]byte(`{"name":"Recovered"}`))
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	client := NewClient(
		WithBaseURL(srv.URL),
		WithUserAgent("music-daemon-test/1.0"),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 100)),
		WithBusyBackoff(5*time.Millisecond),
		WithOutagePolicy(2, 10*time.Second),
		WithClock(func() time.Time { return now }),
	)

	var out struct {
		Name string `json:"name"`
	}
	if err := client.getJSON(context.Background(), "/artist/busy", nil, &out); err != nil {
		t.Fatalf("expected 503 retry to succeed, got: %v", err)
	}
	if out.Name != "Keiichi Okabe" {
		t.Fatalf("name = %q, want Keiichi Okabe", out.Name)
	}
	if gotUA != "music-daemon-test/1.0" || gotFmt != "json" {
		t.Fatalf("headers/query = (%q, %q), want (music-daemon-test/1.0, json)", gotUA, gotFmt)
	}

	// 404 must return *APIError without tripping the outage breaker.
	err := client.getJSON(context.Background(), "/artist/missing", nil, &out)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 APIError, got %v", err)
	}

	// Two consecutive 500s open the outage breaker (threshold=2).
	for range 2 {
		if err := client.getJSON(context.Background(), "/artist/err", nil, &out); err == nil {
			t.Fatal("expected 500 error")
		}
	}
	if err := client.getJSON(context.Background(), "/artist/blocked", nil, &out); !errors.Is(err, ErrUpstreamPaused) {
		t.Fatalf("expected ErrUpstreamPaused, got %v", err)
	}

	// Advancing clock past outagePause allows requests again.
	now = now.Add(11 * time.Second)
	if err := client.getJSON(context.Background(), "/artist/recovered", nil, &out); err != nil {
		t.Fatalf("expected recovered request to succeed, got %v", err)
	}
	if out.Name != "Recovered" {
		t.Fatalf("name = %q, want Recovered", out.Name)
	}
}

func TestListArtistReleaseGroupsPaginationAndCircuitBreaker(t *testing.T) {
	var offsets []string
	var failMode bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		offset := r.URL.Query().Get("offset")
		offsets = append(offsets, offset)
		w.Header().Set("Content-Type", "application/json")
		if offset == "0" {
			items := make([]map[string]any, 100)
			for i := 0; i < 100; i++ {
				items[i] = map[string]any{
					"id":           "11111111-1111-4111-8111-111111111111",
					"title":        "Album Page 1",
					"primary-type": "Album",
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"release-group-count":  102,
				"release-group-offset": 0,
				"release-groups":       items,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"release-group-count":  102,
			"release-group-offset": 100,
			"release-groups": []map[string]any{
				{"id": "22222222-2222-4222-8222-222222222222", "title": "Album Page 2 A", "primary-type": "Album"},
				{"id": "33333333-3333-4333-8333-333333333333", "title": "Album Page 2 B", "primary-type": "EP"},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithOutagePolicy(2, 10*time.Second),
	)
	rgs, err := client.ListArtistReleaseGroups(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("ListArtistReleaseGroups err: %v", err)
	}
	if len(rgs) != 102 {
		t.Fatalf("len(rgs) = %d, want 102", len(rgs))
	}
	if len(offsets) != 2 || offsets[0] != "0" || offsets[1] != "100" {
		t.Fatalf("offsets = %v, want [0 100]", offsets)
	}

	// Verify ListArtistReleaseGroups shares the client's circuit breaker.
	failMode = true
	_, _ = client.ListArtistReleaseGroups(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	_, _ = client.ListArtistReleaseGroups(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	_, err = client.ListArtistReleaseGroups(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if !errors.Is(err, ErrUpstreamPaused) {
		t.Fatalf("expected ErrUpstreamPaused, got %v", err)
	}
}

func TestClassifyExternalLinkAndTimeoutCircuitBreaker(t *testing.T) {
	if got := classifyExternalLink("", "https://127.0.0.1/wiki/Test?wikipedia.org"); got.Kind == "wikipedia" {
		t.Fatalf("expected non-wikipedia host not to classify as wikipedia: %+v", got)
	}
	if got := classifyExternalLink("", "https://en.wikipedia.org/wiki/Bj%C3%B6rk"); got.Kind != "wikipedia" {
		t.Fatalf("expected en.wikipedia.org to classify as wikipedia: %+v", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithHTTPClient(&http.Client{Timeout: 25 * time.Millisecond}),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithOutagePolicy(2, 10*time.Second),
	)
	if bio, _ := cli.fetchArtistBio(context.Background(), "https://127.0.0.1/wiki/Test", ""); bio != "" {
		t.Fatalf("expected non-wikipedia URL bio to be rejected, got %q", bio)
	}
	var out map[string]any
	for range 2 {
		if err := cli.getJSON(context.Background(), "/artist/slow", nil, &out); err == nil {
			t.Fatal("expected timeout error")
		}
	}
	if err := cli.getJSON(context.Background(), "/artist/blocked", nil, &out); !errors.Is(err, ErrUpstreamPaused) {
		t.Fatalf("expected ErrUpstreamPaused after client timeouts, got %v", err)
	}
}

func TestMusicBrainzForbiddenFailFastAndRetryAfter(t *testing.T) {
	var calls403 atomic.Int32
	srv403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls403.Add(1)
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv403.Close()

	cli403 := NewClient(WithBaseURL(srv403.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 1)))
	var out map[string]any
	err := cli403.getJSON(context.Background(), "/artist/403", nil, &out)
	var se *httpclient.HTTPStatusError
	if !errors.As(err, &se) || !se.IsForbidden() {
		t.Fatalf("expected 403 HTTPStatusError, got %v", err)
	}
	if calls403.Load() != 1 {
		t.Fatalf("expected 403 fail fast without retries (calls=%d), want 1", calls403.Load())
	}

	var calls429 atomic.Int32
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls429.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv429.Close()

	cli429 := NewClient(
		WithBaseURL(srv429.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithBusyBackoff(10*time.Millisecond),
	)
	start := time.Now()
	if err := cli429.getJSON(context.Background(), "/artist/429", nil, &out); err != nil {
		t.Fatalf("expected 429 retry to succeed after Retry-After, got %v", err)
	}
	if calls429.Load() != 2 || time.Since(start) < 900*time.Millisecond {
		t.Fatalf("expected 2 calls honoring Retry-After=1s, calls=%d elapsed=%s", calls429.Load(), time.Since(start))
	}
}

func TestSortReleasesForCoverArt(t *testing.T) {
	cands := []domain.Release{
		{MBID: "cd-jp", Status: "Official", Format: "CD", Country: "JP", ReleaseDate: "2020-01-01"},
		{MBID: "dig-us-deluxe", Status: "Official", Format: "Digital Media", Country: "US", Disambiguation: "Deluxe Edition", ReleaseDate: "2021-01-01"},
		{MBID: "dig-gb-plain", Status: "Official", Format: "Digital Media", Country: "GB", ReleaseDate: "2020-05-01"},
		{MBID: "dig-xw-plain", Status: "Official", Format: "Digital Media", Country: "XW", ReleaseDate: "2020-06-01"},
		{MBID: "bootleg-xw", Status: "Bootleg", Format: "Digital Media", Country: "XW", ReleaseDate: "2019-01-01"},
	}
	ranked := SortReleasesForCoverArt(cands)
	wantOrder := []string{"dig-xw-plain", "dig-gb-plain", "dig-us-deluxe", "cd-jp", "bootleg-xw"}
	for i, want := range wantOrder {
		if ranked[i].MBID != want {
			t.Fatalf("rank[%d] = %q, want %q (full=%v)", i, ranked[i].MBID, want, ranked)
		}
	}
}

func TestInteractivePriorityBlocksBackgroundAndHandles503(t *testing.T) {
	var intCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/artist/int" && intCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"id":"11111111-1111-4111-8111-111111111111","name":"Artist"}`))
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithBusyBackoff(10*time.Millisecond),
	)
	release := cli.priorityGate.EnterInteractive()
	bgCtx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	var out map[string]any
	err := cli.getJSON(bgCtx, "/artist/bg", nil, &out)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected background request to pause while interactive is active, got %v", err)
	}
	release()

	intCtx := httpclient.WithInteractivePriority(context.Background())
	if err := cli.getJSON(intCtx, "/artist/int", nil, &out); err != nil {
		t.Fatalf("interactive 503 retry failed: %v", err)
	}
	if intCalls.Load() != 2 {
		t.Fatalf("expected 2 calls for interactive 503 retry, got %d", intCalls.Load())
	}

	// Interactive requests also bypass an open background outage pause.
	cli.outageMu.Lock()
	cli.pausedUntil = time.Now().Add(time.Minute)
	cli.outageMu.Unlock()
	if err := cli.getJSON(context.Background(), "/artist/bg-blocked", nil, &out); !errors.Is(err, ErrUpstreamPaused) {
		t.Fatalf("expected background request to hit ErrUpstreamPaused, got %v", err)
	}
	if err := cli.getJSON(intCtx, "/artist/int-bypass", nil, &out); err != nil {
		t.Fatalf("expected interactive request to bypass outage pause, got %v", err)
	}
}

func TestClient503SmallRetryAfterSurvives3RetriesWithJitter(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n <= 3 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"11111111-1111-4111-8111-111111111111"}`))
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithBusyBackoff(10*time.Millisecond),
	)
	// Verify computeBusyBackoff honors Retry-After >= 1s while adding jitter.
	errWithRA := &APIError{StatusCode: http.StatusServiceUnavailable, RetryAfter: time.Second}
	d := cli.computeBusyBackoff(context.Background(), 2, errWithRA, 30*time.Second)
	if d < time.Second {
		t.Fatalf("computeBusyBackoff = %s, want >= 1s", d)
	}

	// Verify 3 default retries (4 total attempts) succeed when server returns 3x 503.
	var callsFast atomic.Int32
	srvFast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if callsFast.Add(1) <= 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srvFast.Close()

	cliFast := NewClient(
		WithBaseURL(srvFast.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithBusyBackoff(5*time.Millisecond),
	)
	var out map[string]any
	if err := cliFast.getJSON(context.Background(), "/release/test", nil, &out); err != nil {
		t.Fatalf("expected 3x 503 to succeed within default 3 retries, got %v", err)
	}
	if callsFast.Load() != 4 {
		t.Fatalf("calls = %d, want 4", callsFast.Load())
	}
}

func TestSearchCatalogCachesPartialResultsAndSearchArtistsIsSingleCall(t *testing.T) {
	var artistHits, rgHits, recHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/artist":
			artistHits.Add(1)
			_, _ = w.Write([]byte(`{"artists":[{"id":"11111111-1111-4111-8111-111111111111","name":"Test Artist","score":100}]}`))
		case "/release-group":
			rgHits.Add(1)
			_, _ = w.Write([]byte(`{"release-groups":[{"id":"22222222-2222-4222-8222-222222222222","title":"Test Album","primary-type":"Album","score":95}]}`))
		case "/recording":
			recHits.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithBusyBackoff(time.Millisecond),
	)

	res1, err := cli.SearchCatalog(context.Background(), "Test Artist")
	if err != nil {
		t.Fatalf("SearchCatalog partial err: %v", err)
	}
	if len(res1.Artists) != 1 || len(res1.Albums) != 1 {
		t.Fatalf("expected artist and album hits, got %+v", res1)
	}
	if recHits.Load() != 1 {
		t.Fatalf("expected 0 retries on /recording in SearchCatalog, got %d hits", recHits.Load())
	}

	// Second call should hit partial cache without re-querying MB.
	res2, err := cli.SearchCatalog(context.Background(), "Test Artist")
	if err != nil || len(res2.Artists) != 1 {
		t.Fatalf("cached partial SearchCatalog failed: res=%+v err=%v", res2, err)
	}
	if artistHits.Load() != 1 || rgHits.Load() != 1 || recHits.Load() != 1 {
		t.Fatalf("expected partial cache hit, got artist=%d rg=%d rec=%d", artistHits.Load(), rgHits.Load(), recHits.Load())
	}

	// SearchArtists should query only /artist.
	hits, err := cli.SearchArtists(context.Background(), "Another Artist", 8)
	if err != nil || len(hits) != 1 {
		t.Fatalf("SearchArtists failed: hits=%+v err=%v", hits, err)
	}
	if rgHits.Load() != 1 || recHits.Load() != 1 {
		t.Fatalf("SearchArtists should not hit release-group or recording, got rg=%d rec=%d", rgHits.Load(), recHits.Load())
	}
}

func TestAPIErrorFormatting503And429(t *testing.T) {
	rawJSON := `{"error":"Your requests are exceeding the allowable rate limit."}`

	err503 := &APIError{
		StatusCode: http.StatusServiceUnavailable,
		Endpoint:   "/release",
		Body:       rawJSON,
		RetryAfter: 5 * time.Second,
	}
	if got := err503.Error(); got != "MusicBrainz is busy (HTTP 503)" {
		t.Fatalf("503 Error() = %q, want %q", got, "MusicBrainz is busy (HTTP 503)")
	}
	if err503.Body != rawJSON || err503.RetryAfter != 5*time.Second || err503.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected Body, RetryAfter, StatusCode preserved on 503 APIError: %+v", err503)
	}

	err429 := &APIError{
		StatusCode: http.StatusTooManyRequests,
		Endpoint:   "/artist",
		Body:       rawJSON,
		RetryAfter: 10 * time.Second,
	}
	if got := err429.Error(); got != "MusicBrainz rate-limited (HTTP 429)" {
		t.Fatalf("429 Error() = %q, want %q", got, "MusicBrainz rate-limited (HTTP 429)")
	}
	if err429.Body != rawJSON || err429.RetryAfter != 10*time.Second || err429.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected Body, RetryAfter, StatusCode preserved on 429 APIError: %+v", err429)
	}

	err404 := &APIError{
		StatusCode: http.StatusNotFound,
		Endpoint:   "/artist/missing",
		Body:       "not found",
	}
	if got := err404.Error(); got != "musicbrainz /artist/missing returned HTTP 404: not found" {
		t.Fatalf("404 Error() = %q, want detailed message", got)
	}
}

func TestGetReleaseGroupReleasesAdvancesOffsetByReturnedCount(t *testing.T) {
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offset := r.URL.Query().Get("offset")
		offsets = append(offsets, offset)
		w.Header().Set("Content-Type", "application/json")
		if offset == "0" {
			// Simulate MusicBrainz shrinking a limit=100 page to 2 items while release-count=3.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"release-count": 3,
				"releases": []map[string]any{
					{"id": "11111111-1111-4111-8111-111111111111", "title": "Edition 1"},
					{"id": "22222222-2222-4222-8222-222222222222", "title": "Edition 2"},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"release-count": 3,
			"releases": []map[string]any{
				{"id": "33333333-3333-4333-8333-333333333333", "title": "Edition 3"},
			},
		})
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
	)
	rels, err := cli.GetReleaseGroupReleases(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("GetReleaseGroupReleases err: %v", err)
	}
	if len(rels) != 3 {
		t.Fatalf("len(rels) = %d, want 3", len(rels))
	}
	if len(offsets) != 2 || offsets[0] != "0" || offsets[1] != "2" {
		t.Fatalf("offsets = %v, want [0 2]", offsets)
	}
}

func TestSearchReleasesAndRecordingsDismaxFallback(t *testing.T) {
	type seenReq struct {
		path   string
		query  string
		dismax string
	}
	var reqs []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		reqs = append(reqs, seenReq{
			path:   r.URL.Path,
			query:  q.Get("query"),
			dismax: q.Get("dismax"),
		})
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/release":
			if q.Get("dismax") == "true" {
				_, _ = w.Write([]byte(`{"releases":[{"id":"11111111-1111-4111-8111-111111111111","title":"Fate/stay night [OST]"}]}`))
				return
			}
			if q.Get("query") == "artist:Aimer" {
				_, _ = w.Write([]byte(`{"releases":[]}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"parse error"}`))
		case "/recording":
			if q.Get("dismax") == "true" {
				_, _ = w.Write([]byte(`{"recordings":[{"id":"22222222-2222-4222-8222-222222222222","title":"A/Z [TV Size]"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"recordings":[]}`))
		}
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
	)

	// 1. Raw release query with special Lucene chars retries with dismax=true on HTTP 400.
	rels, err := cli.SearchReleases(context.Background(), "Fate/stay night [OST]", 10)
	if err != nil || len(rels) != 1 {
		t.Fatalf("SearchReleases dismax fallback failed: len=%d err=%v", len(rels), err)
	}
	if len(reqs) != 2 || reqs[0].dismax != "" || reqs[1].dismax != "true" {
		t.Fatalf("unexpected SearchReleases requests: %+v", reqs)
	}

	// 2. Standard fielded release query stays on default edismax (no dismax fallback).
	reqs = nil
	_, err = cli.SearchReleases(context.Background(), "artist:Aimer", 10)
	if err != nil {
		t.Fatalf("fielded SearchReleases err: %v", err)
	}
	if len(reqs) != 1 || reqs[0].dismax != "" {
		t.Fatalf("fielded query must not use dismax fallback, got: %+v", reqs)
	}

	// 3. Raw recording query with special chars retries with dismax=true when primary returns empty.
	reqs = nil
	recs, err := cli.SearchRecordings(context.Background(), "A/Z [TV Size]", 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("SearchRecordings dismax fallback failed: len=%d err=%v", len(recs), err)
	}
	if len(reqs) != 2 || reqs[0].dismax != "" || reqs[1].dismax != "true" || reqs[1].query != "A/Z [TV Size]" {
		t.Fatalf("unexpected SearchRecordings requests: %+v", reqs)
	}
}
