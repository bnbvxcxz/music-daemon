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

func TestGetApplicationStatusAndShares(t *testing.T) {
	var shareMode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v0/application":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": map[string]any{"current": "0.22.2", "full": "0.22.2.0"},
				"server":  map[string]any{"state": "Connected, LoggedIn", "isConnected": true, "isLoggedIn": true},
			})
		case "/api/v0/shares":
			switch shareMode.Load() {
			case 0:
				_, _ = w.Write([]byte(`[]`))
			case 1:
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": "s1", "alias": "music", "localPath": "/music", "directories": 0, "files": 0},
				})
			default:
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"id": "s1", "alias": "music", "localPath": "/music", "directories": 12, "files": 150},
					{"id": "s2", "alias": "ost", "localPath": "/vg-ost", "directories": 3, "files": 40},
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, WithAPIKey("test-key"))
	ctx := context.Background()

	app, err := client.GetApplicationStatus(ctx)
	if err != nil {
		t.Fatalf("GetApplicationStatus: %v", err)
	}
	if !app.IsConnected || !app.IsLoggedIn || app.Version != "0.22.2" {
		t.Fatalf("unexpected ApplicationStatus: %+v", app)
	}

	// 1. Empty shares array -> not sharing.
	shares, err := client.GetShares(ctx)
	if err != nil {
		t.Fatalf("GetShares empty: %v", err)
	}
	if !shares.IsNotSharing() || shares.ShareCount != 0 {
		t.Fatalf("expected IsNotSharing=true for empty shares, got %+v", shares)
	}

	// 2. Configured share with 0 directories and 0 files -> not sharing.
	shareMode.Store(1)
	shares, err = client.GetShares(ctx)
	if err != nil {
		t.Fatalf("GetShares zero counts: %v", err)
	}
	if !shares.IsNotSharing() || shares.ShareCount != 1 {
		t.Fatalf("expected IsNotSharing=true for 0/0 share, got %+v", shares)
	}

	// 3. Populated shares -> sharing active.
	shareMode.Store(2)
	shares, err = client.GetShares(ctx)
	if err != nil {
		t.Fatalf("GetShares populated: %v", err)
	}
	if shares.IsNotSharing() || shares.TotalDirs != 15 || shares.TotalFiles != 190 {
		t.Fatalf("unexpected populated shares summary: %+v", shares)
	}
}

func TestIsNewerVersion(t *testing.T) {
	cases := []struct {
		current string
		latest  string
		want    bool
	}{
		{"0.22.2", "0.22.3", true},
		{"v0.22.2", "v0.23.0", true},
		{"0.22.2.0", "0.22.2", false},
		{"0.22.2.0+abc123", "0.22.2", false},
		{"0.22.3", "0.22.2", false},
		{"0.22.3-rc1", "0.22.3", true},
		{"0.22.3", "0.22.3-rc1", false},
		{"", "0.22.3", false},
		{"invalid", "0.22.3", false},
	}
	for _, tc := range cases {
		if got := IsNewerVersion(tc.current, tc.latest); got != tc.want {
			t.Errorf("IsNewerVersion(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.want)
		}
	}
}

func TestReleaseCheckerCachesAndFailsSilently(t *testing.T) {
	var hits atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)
	var tag atomic.Value
	tag.Store("0.22.3")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		code := int(status.Load())
		if code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": tag.Load().(string)})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rc := NewReleaseCheckerWithClient(srv.Client(), srv.URL, 12*time.Hour, func() time.Time { return now })

	got, ok := rc.LatestRelease(context.Background())
	if !ok || got != "0.22.3" {
		t.Fatalf("first LatestRelease = (%q, %v), want (0.22.3, true)", got, ok)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit, got %d", hits.Load())
	}

	// Within 12h TTL: must use cached value without hitting server.
	now = now.Add(6 * time.Hour)
	tag.Store("0.22.4")
	got, ok = rc.LatestRelease(context.Background())
	if !ok || got != "0.22.3" || hits.Load() != 1 {
		t.Fatalf("cached LatestRelease = (%q, %v) hits=%d", got, ok, hits.Load())
	}

	// After 12h TTL with rate limit (429): must fail silently and preserve previous cached tag.
	now = now.Add(7 * time.Hour)
	status.Store(http.StatusTooManyRequests)
	got, ok = rc.LatestRelease(context.Background())
	if !ok || got != "0.22.3" || hits.Load() != 2 {
		t.Fatalf("rate-limited LatestRelease = (%q, %v) hits=%d", got, ok, hits.Load())
	}

	// After another 12h TTL with 200: refreshes to new tag.
	now = now.Add(13 * time.Hour)
	status.Store(http.StatusOK)
	got, ok = rc.LatestRelease(context.Background())
	if !ok || got != "0.22.4" || hits.Load() != 3 {
		t.Fatalf("refreshed LatestRelease = (%q, %v) hits=%d", got, ok, hits.Load())
	}

	// Offline/unreachable server on fresh checker fails silently with ("", false).
	srv.Close()
	offlineRC := NewReleaseCheckerWithClient(srv.Client(), srv.URL, 12*time.Hour, time.Now)
	if got, ok := offlineRC.LatestRelease(context.Background()); ok || got != "" {
		t.Fatalf("expected silent empty return when offline, got (%q, %v)", got, ok)
	}
}

func TestReleaseCheckerCanceledContextDoesNotPoisonCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "0.22.5"})
	}))
	defer srv.Close()

	rc := NewReleaseCheckerWithClient(srv.Client(), srv.URL, 12*time.Hour, time.Now)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if got, ok := rc.LatestRelease(canceledCtx); ok || got != "" {
		t.Fatalf("expected empty result on canceled context, got (%q, %v)", got, ok)
	}
	got, ok := rc.LatestRelease(context.Background())
	if !ok || got != "0.22.5" || hits.Load() != 1 {
		t.Fatalf("expected fresh fetch after canceled ctx, got (%q, %v) hits=%d", got, ok, hits.Load())
	}
}

func TestGetSharesRejectsUnexpectedObjectShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"unexpected": true}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	if _, err := client.GetShares(context.Background()); err == nil {
		t.Fatal("expected error for unrecognized /api/v0/shares object payload")
	}
}

func TestReleaseCheckerFailureBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	rc := NewReleaseCheckerWithClient(srv.Client(), srv.URL, 12*time.Hour, func() time.Time { return now })

	// 1st failure hits upstream and triggers 5m backoff.
	if tag, ok := rc.LatestRelease(context.Background()); ok || tag != "" || hits.Load() != 1 {
		t.Fatalf("expected 1st failure hit, got (%q, %v) hits=%d", tag, ok, hits.Load())
	}
	// 2m later: still within 5m backoff -> no upstream hit.
	now = now.Add(2 * time.Minute)
	if _, ok := rc.LatestRelease(context.Background()); ok || hits.Load() != 1 {
		t.Fatalf("expected backoff to suppress retry at +2m, hits=%d", hits.Load())
	}
	// 6m later: backoff expired -> 2nd failure triggers 10m backoff.
	now = now.Add(4 * time.Minute)
	if _, ok := rc.LatestRelease(context.Background()); ok || hits.Load() != 2 {
		t.Fatalf("expected retry after 5m backoff, hits=%d", hits.Load())
	}
	// 8m later: still within 10m backoff -> no upstream hit.
	now = now.Add(8 * time.Minute)
	if _, ok := rc.LatestRelease(context.Background()); ok || hits.Load() != 2 {
		t.Fatalf("expected 10m backoff to suppress retry at +8m, hits=%d", hits.Load())
	}
}
