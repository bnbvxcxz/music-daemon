package mb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestScoreReleaseMatch(t *testing.T) {
	cases := []struct {
		name       string
		rel        domain.Release
		wantArtist string
		wantAlbum  string
		trackCount int
		minScore   int
		maxScore   int
	}{
		{
			name: "exact official match with matching track count and date",
			rel: domain.Release{
				ArtistCredit: "boards of canada",
				Title:        "music has the right to children",
				TrackCount:   17,
				Status:       "Official",
				ReleaseDate:  "1998-04-20",
			},
			wantArtist: "boards of canada",
			wantAlbum:  "music has the right to children",
			trackCount: 17,
			minScore:   130,
			maxScore:   140,
		},
		{
			name: "partial artist and album with close track count",
			rel: domain.Release{
				ArtistCredit: "boards of canada feat. x",
				Title:        "music has the right to children (deluxe)",
				TrackCount:   19,
			},
			wantArtist: "boards of canada",
			wantAlbum:  "music has the right to children",
			trackCount: 17,
			minScore:   60,
			maxScore:   70,
		},
		{
			name: "huge track count mismatch penalized",
			rel: domain.Release{
				ArtistCredit: "other",
				Title:        "other",
				TrackCount:   40,
			},
			wantArtist: "boards of canada",
			wantAlbum:  "geogaddi",
			trackCount: 10,
			minScore:   -30,
			maxScore:   0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scoreReleaseMatch(tc.rel, tc.wantArtist, tc.wantAlbum, tc.trackCount)
			if got < tc.minScore || got > tc.maxScore {
				t.Fatalf("scoreReleaseMatch() = %d, want in [%d, %d]", got, tc.minScore, tc.maxScore)
			}
		})
	}
}

func TestSingleflightRetryTierAndCallerDeadlineIsolation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"11111111-1111-4111-8111-111111111111","name":"Test"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithOutagePolicy(2, time.Minute))
	// Caller 1 has a short deadline: returns DeadlineExceeded without incrementing c.failures.
	shortCtx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()
	var dst map[string]any
	err := cli.getJSON(WithMaxBusyRetries(shortCtx, 0), "/artist/11111111-1111-4111-8111-111111111111", nil, &dst)
	if err == nil {
		t.Fatal("expected error for short caller deadline")
	}
	cli.outageMu.Lock()
	failuresAfterShort := cli.failures
	cli.outageMu.Unlock()
	if failuresAfterShort != 0 {
		t.Fatalf("caller deadline exceeded incremented outage failures to %d, want 0", failuresAfterShort)
	}

	// Caller 2 with retry tier 2 succeeds and is not poisoned by Caller 1's sfKey.
	var dst2 map[string]any
	if err := cli.getJSON(WithMaxBusyRetries(context.Background(), 2), "/artist/11111111-1111-4111-8111-111111111111", nil, &dst2); err != nil {
		t.Fatalf("retry-tier=2 getJSON failed: %v", err)
	}
	if dst2["name"] != "Test" {
		t.Fatalf("unexpected payload: %+v", dst2)
	}
}
