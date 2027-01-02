package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcoustIDLookupFingerprintCachesRepeatedQueries(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"results": []map[string]any{{
				"id":    "aid-1",
				"score": 0.99,
				"recordings": []map[string]any{{
					"id":      "11111111-1111-1111-1111-111111111111",
					"title":   "Test Track",
					"artists": []map[string]any{{"id": "22222222-2222-2222-2222-222222222222", "name": "Test Artist"}},
				}},
			}},
		})
	}))
	defer srv.Close()

	cli := NewAcoustIDClient("app-key", "fpcalc")
	cli.BaseURL = srv.URL
	cli.HTTPClient = srv.Client()
	cli.Spacing = time.Millisecond

	res1, err := cli.LookupFingerprint(context.Background(), 200, "AQAA-test-fp")
	if err != nil {
		t.Fatalf("first LookupFingerprint: %v", err)
	}
	if len(res1) != 1 || res1[0].Title != "Test Track" {
		t.Fatalf("unexpected first result: %+v", res1)
	}
	// Mutating returned slice must not corrupt cached entry.
	res1[0].Title = "mutated"

	res2, err := cli.LookupFingerprint(context.Background(), 200, "AQAA-test-fp")
	if err != nil {
		t.Fatalf("second LookupFingerprint: %v", err)
	}
	if len(res2) != 1 || res2[0].Title != "Test Track" {
		t.Fatalf("unexpected cached result: %+v", res2)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 remote AcoustID call (second served from cache), got %d", got)
	}

	// Different duration must miss cache.
	if _, err := cli.LookupFingerprint(context.Background(), 201, "AQAA-test-fp"); err != nil {
		t.Fatalf("third LookupFingerprint: %v", err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 remote AcoustID calls after duration change, got %d", got)
	}
}
