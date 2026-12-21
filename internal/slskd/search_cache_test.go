package slskd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestSearchCacheHitExpiryEvictionAndBypass(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var searchCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			n := searchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "s-" + string(rune('0'+n))})
		case r.Method == http.MethodGet && len(r.URL.Path) > len("/api/v0/searches/"):
			_ = json.NewEncoder(w).Encode(Search{
				ID:         "s-1",
				IsComplete: true,
				State:      "Completed",
				Responses: []SearchResponse{{
					Username: "peer1",
					Files:    []SearchFile{{Filename: "track.flac", Size: 1234}},
				}},
			})
		case r.Method == http.MethodPut || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(
		srv.URL,
		WithSearchSpacing(time.Millisecond),
		WithPollInterval(time.Millisecond),
		WithSearchCache(2*time.Minute, 2),
	)
	cli.now = func() time.Time { return now }
	cli.searchCache.now = cli.now

	// 1. First query populates cache; normalized variant hits cache without calling slskd.
	res1, err := cli.SearchAndPoll(context.Background(), "Artist   Album", SearchOptions{})
	if err != nil || len(res1.Responses) != 1 {
		t.Fatalf("first SearchAndPoll: res=%+v err=%v", res1, err)
	}
	res2, err := cli.SearchAndPoll(context.Background(), "  artist album ", SearchOptions{})
	if err != nil || len(res2.Responses) != 1 {
		t.Fatalf("cached SearchAndPoll: res=%+v err=%v", res2, err)
	}
	if got := searchCalls.Load(); got != 1 {
		t.Fatalf("expected 1 upstream search on cache hit, got %d", got)
	}

	// 2. Explicit BypassCache forces a fresh upstream search.
	if _, err := cli.SearchAndPoll(context.Background(), "artist album", SearchOptions{BypassCache: true}); err != nil {
		t.Fatalf("BypassCache SearchAndPoll: %v", err)
	}
	if got := searchCalls.Load(); got != 2 {
		t.Fatalf("expected 2 upstream searches after BypassCache, got %d", got)
	}

	// 3. Explicit Invalidate forces a fresh upstream search.
	cli.InvalidateSearchCache("ARTIST ALBUM")
	if _, err := cli.SearchAndPoll(context.Background(), "artist album", SearchOptions{}); err != nil {
		t.Fatalf("post-Invalidate SearchAndPoll: %v", err)
	}
	if got := searchCalls.Load(); got != 3 {
		t.Fatalf("expected 3 upstream searches after Invalidate, got %d", got)
	}

	// 4. TTL expiry forces a fresh upstream search.
	now = now.Add(3 * time.Minute)
	if _, err := cli.SearchAndPoll(context.Background(), "artist album", SearchOptions{}); err != nil {
		t.Fatalf("post-TTL SearchAndPoll: %v", err)
	}
	if got := searchCalls.Load(); got != 4 {
		t.Fatalf("expected 4 upstream searches after TTL expiry, got %d", got)
	}

	// 5. Bounded maxEntries=2 evicts oldest entry.
	if _, err := cli.SearchAndPoll(context.Background(), "second query", SearchOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SearchAndPoll(context.Background(), "third query", SearchOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := searchCalls.Load(); got != 6 {
		t.Fatalf("expected 6 upstream searches, got %d", got)
	}
	// "artist album" should have been evicted when "third query" was inserted.
	if _, ok := cli.searchCache.Get("artist album"); ok {
		t.Fatalf("expected oldest entry 'artist album' to be evicted at capacity=2")
	}
}
