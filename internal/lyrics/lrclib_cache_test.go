package lyrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"golang.org/x/time/rate"
)

func TestLRCLIBClientCacheBoundedAndNotFoundExpires(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Query().Get("track_name") == "miss" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          1,
			"trackName":   r.URL.Query().Get("track_name"),
			"artistName":  "A",
			"plainLyrics": "hello",
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cli := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 100)))
	cli.now = func() time.Time { return now }

	// 1. not_found is cached briefly, then expires after lrclibNotFoundTTL.
	res, err := cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "miss"})
	if err != nil || res.Status != domain.LyricStatusNotFound {
		t.Fatalf("first miss = (%+v, %v)", res, err)
	}
	firstHits := hits.Load()
	_, _ = cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "miss"})
	if hits.Load() != firstHits {
		t.Fatalf("expected cached not_found within TTL")
	}
	now = now.Add(lrclibNotFoundTTL + time.Minute)
	_, _ = cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "miss"})
	if hits.Load() == firstHits {
		t.Fatalf("expected expired not_found to re-query LRCLIB")
	}

	// 2. Cache size is strictly bounded by lrclibMaxCacheEntries.
	for i := 0; i < lrclibMaxCacheEntries+100; i++ {
		_, err := cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: fmt.Sprintf("track-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
	}
	cli.mu.Lock()
	cacheLen := len(cli.cache)
	cli.mu.Unlock()
	if cacheLen > lrclibMaxCacheEntries {
		t.Fatalf("cache size %d exceeded max %d", cacheLen, lrclibMaxCacheEntries)
	}
}

func TestLRCLIBForbiddenAndRateLimitNoCachePoisoning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		retry  string
	}{
		{name: "403_forbidden", status: http.StatusForbidden},
		{name: "429_retry_after", status: http.StatusTooManyRequests, retry: "30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					if tc.retry != "" {
						w.Header().Set("Retry-After", tc.retry)
					}
					http.Error(w, "blocked", tc.status)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "plainLyrics": "recovered"})
			}))
			defer srv.Close()

			now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
			cli := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 10)))
			cli.now = func() time.Time { return now }

			_, err := cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "Song"})
			var se *httpclient.HTTPStatusError
			if !errors.As(err, &se) || se.StatusCode != tc.status {
				t.Fatalf("expected HTTP %d error, got %v", tc.status, err)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected fail-fast single request (no /search fallback), calls=%d", calls.Load())
			}
			// Immediate retry must honor cooldown without hitting server.
			if _, err2 := cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "Song"}); err2 == nil {
				t.Fatal("expected cooldown error on immediate retry")
			}
			if calls.Load() != 1 {
				t.Fatalf("expected cooldown to avoid hitting server, calls=%d", calls.Load())
			}
			// Advancing clock past cooldown succeeds (not poisoned as not_found).
			now = now.Add(20 * time.Minute)
			res, err3 := cli.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "Song"})
			if err3 != nil || res.PlainLyrics != "recovered" {
				t.Fatalf("expected clean recovery after cooldown, got res=%+v err=%v", res, err3)
			}
		})
	}
}
