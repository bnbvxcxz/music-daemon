package slskd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"golang.org/x/time/rate"
)

func TestSearchAndPollDeletesSearch(t *testing.T) {
	var mu sync.Mutex
	var pollCount int
	var deletedID string
	var gotAPIKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotAPIKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "search-123"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/searches/search-123":
			pollCount++
			resp := Search{
				ID:            "search-123",
				State:         "InProgress",
				IsComplete:    pollCount >= 2,
				ResponseCount: 1,
				Responses: []SearchResponse{
					{
						Username: "peerA",
						Files: []SearchFile{
							{Filename: `@@peerA\Artist\Album\01 - Track.flac`, Size: 30000000, Length: 240},
							{Filename: `@@peerA\Artist\Album\Album.cue`, Size: 1024},
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v0/searches/search-123":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v0/searches/search-123":
			deletedID = "search-123"
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(
		srv.URL,
		WithAPIKey("secret-key"),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithSearchTimeouts(2*time.Second, time.Second),
	)

	res, err := client.SearchAndPoll(context.Background(), "Artist Album", SearchOptions{ID: "search-123"})
	if err != nil {
		t.Fatalf("SearchAndPoll failed: %v", err)
	}
	if gotAPIKey != "secret-key" {
		t.Fatalf("expected X-API-Key header, got %q", gotAPIKey)
	}
	if deletedID != "search-123" {
		t.Fatalf("expected search-123 to be deleted, got %q", deletedID)
	}
	if len(res.Responses) != 1 || res.Responses[0].Username != "peerA" {
		t.Fatalf("unexpected responses: %+v", res.Responses)
	}
}

func TestCreateSearchOmitsEmptyID(t *testing.T) {
	var seen []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches" {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			seen = append(seen, body)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "srv-gen-guid"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, WithRateLimiter(rate.NewLimiter(rate.Inf, 5)), WithSearchSpacing(0))
	if _, err := cli.CreateSearch(context.Background(), "Artist Album", SearchOptions{}); err != nil {
		t.Fatalf("CreateSearch empty id error: %v", err)
	}
	if _, err := cli.CreateSearch(context.Background(), "Artist Album", SearchOptions{ID: "explicit-id"}); err != nil {
		t.Fatalf("CreateSearch explicit id error: %v", err)
	}
	if len(seen) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(seen))
	}
	if _, hasID := seen[0]["id"]; hasID {
		t.Fatalf("expected 'id' omitted when empty, got body=%+v", seen[0])
	}
	if seen[1]["id"] != "explicit-id" {
		t.Fatalf("expected explicit-id preserved, got %+v", seen[1])
	}
}

func TestWaitForTransfersSuccessAndStall(t *testing.T) {
	var mu sync.Mutex
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/api/v0/transfers/downloads/peerA" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"enqueued": []Transfer{
					{ID: "t1", Username: "peerA", Filename: "01.flac", State: "Queued", Size: 100},
					{ID: "t2", Username: "peerA", Filename: "02.flac", State: "Queued", Size: 200},
				},
			})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v0/transfers/downloads" {
			calls++
			s1, b1 := "InProgress", int64(50)
			s2, b2 := "InProgress", int64(100)
			if calls >= 2 {
				s1, b1 = "Completed, Succeeded", 100
				s2, b2 = "Completed, Succeeded", 200
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"directories": []map[string]any{
						{
							"files": []Transfer{
								{ID: "t1", Username: "peerA", Filename: "01.flac", State: s1, BytesTransferred: b1, Size: 100},
								{ID: "t2", Username: "peerA", Filename: "02.flac", State: s2, BytesTransferred: b2, Size: 200},
							},
						},
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithStallTimeout(time.Second),
	)

	enq, err := client.EnqueueBatch(context.Background(), "peerA", []EnqueueFile{
		{Filename: "01.flac", Size: 100},
		{Filename: "02.flac", Size: 200},
	})
	if err != nil {
		t.Fatalf("EnqueueBatch: %v", err)
	}
	done, err := client.WaitForTransfers(context.Background(), "peerA", []string{enq.Transfers[0].ID, enq.Transfers[1].ID})
	if err != nil {
		t.Fatalf("WaitForTransfers: %v", err)
	}
	if len(done) != 2 {
		t.Fatalf("expected 2 transfers, got %d", len(done))
	}

	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"directories": []map[string]any{{"files": []Transfer{
				{ID: "t1", Username: "peerA", Filename: "01.flac", State: "Queued", BytesTransferred: 0},
			}}}},
		})
	}))
	defer stallSrv.Close()

	stallClient := NewClient(
		stallSrv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithStallTimeout(25*time.Millisecond),
	)
	_, err = stallClient.WaitForTransfers(context.Background(), "peerA", []string{"t1"})
	if !errors.Is(err, ErrTransferStalled) {
		t.Fatalf("expected ErrTransferStalled, got %v", err)
	}

	// Mid-transfer transient 503 (slskd restart) recovers once slskd comes back.
	var restartPolls int
	restartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		restartPolls++
		if restartPolls <= 2 {
			http.Error(w, "restarting", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"directories": []map[string]any{{"files": []Transfer{
				{ID: "t1", Username: "peerA", Filename: "01.flac", State: "Completed, Succeeded", BytesTransferred: 100},
			}}}},
		})
	}))
	defer restartSrv.Close()

	restartClient := NewClient(
		restartSrv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithStallTimeout(time.Second),
	)
	res, err := restartClient.WaitForTransfers(context.Background(), "peerA", []string{"t1"})
	if err != nil || len(res) != 1 {
		t.Fatalf("expected recovery after mid-transfer 503, got (%+v, %v)", res, err)
	}
}

func TestTranslateDownloadPath(t *testing.T) {
	got, err := TranslateDownloadPath("/downloads", "/srv/slskd", `/downloads/peerA/Album/01 - Track.flac`)
	if err != nil {
		t.Fatalf("TranslateDownloadPath: %v", err)
	}
	want := filepath.Join("/srv/slskd", "peerA", "Album", "01 - Track.flac")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	got2, err := TranslateDownloadPath("", "/srv/slskd", `@@peerA\Artist\Album\01 - Track.flac`)
	if err != nil {
		t.Fatalf("TranslateDownloadPath @@peer: %v", err)
	}
	want2 := filepath.Join("/srv/slskd", "Artist", "Album", "01 - Track.flac")
	if got2 != want2 {
		t.Fatalf("got %q, want %q", got2, want2)
	}
}

func TestGroupSearchResultsAndQueries(t *testing.T) {
	responses := []SearchResponse{
		{
			Username: "BadPeer",
			Files: []SearchFile{
				{Filename: `@@BadPeer\Album\01.flac`, Size: 100},
			},
		},
		{
			Username: "GoodPeer",
			Files: []SearchFile{
				{Filename: `@@GoodPeer\Album\01.flac`, Size: 100, Length: 180},
				{Filename: `@@GoodPeer\Album\02.flac`, Size: 100, Length: 200, IsLocked: true},
				{Filename: `@@GoodPeer\Album\folder.jpg`, Size: 50},
				{Filename: `@@GoodPeer\Album\album.cue`, Size: 20},
			},
		},
	}

	groups := GroupSearchResults(responses, []string{"badpeer"})
	if len(groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(groups))
	}
	if groups[0].Username != "GoodPeer" {
		t.Fatalf("expected GoodPeer, got %q", groups[0].Username)
	}
	if len(groups[0].Files) != 2 || len(groups[0].Listing.Files) != 2 {
		t.Fatalf("expected 2 unlocked files (audio + cue), got %d", len(groups[0].Files))
	}

	tiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName:  "Weezer",
		AlbumName:   "Weezer",
		ReleaseYear: "1994",
	})
	if len(tiers) == 0 || tiers[0].Queries[0] != "Weezer 1994" {
		t.Fatalf("expected self-titled query 'Weezer 1994', got %+v", tiers)
	}
}

func TestTranslateDownloadPathDistinctRoots(t *testing.T) {
	c := NewClient("http://slskd:5030", WithDownloadRoots("/slskd/complete", "/mnt/host-downloads"))
	got, err := c.TranslatePath(`/slskd/complete/Artist/Album/02 - Song.flac`)
	if err != nil {
		t.Fatalf("TranslatePath: %v", err)
	}
	want := filepath.Join("/mnt/host-downloads", "Artist", "Album", "02 - Song.flac")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTranslateDownloadPathProbeLayouts(t *testing.T) {
	t.Run("prefers leafDir/filename over fullRemoteSubpath", func(t *testing.T) {
		root := t.TempDir()
		leafPath := filepath.Join(root, "Album", "01.flac")
		fullPath := filepath.Join(root, "Music", "Artist", "Album", "01.flac")
		if err := os.MkdirAll(filepath.Dir(leafPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(leafPath, []byte("a"), 0o644)
		_ = os.WriteFile(fullPath, []byte("b"), 0o644)

		got, err := TranslateDownloadPath("/downloads", root, `@@peer\Music\Artist\Album\01.flac`)
		if err != nil {
			t.Fatalf("TranslateDownloadPath err: %v", err)
		}
		if got != leafPath {
			t.Fatalf("got %q, want leaf path %q", got, leafPath)
		}
	})

	t.Run("matches fullRemoteSubpath then flat filename then recursive leaf", func(t *testing.T) {
		root := t.TempDir()
		fullPath := filepath.Join(root, "Artist", "Album", "02.flac")
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(fullPath, []byte("b"), 0o644)
		got, err := TranslateDownloadPath("/downloads", root, `/downloads/Artist/Album/02.flac`)
		if err != nil || got != fullPath {
			t.Fatalf("fullRemoteSubpath got (%q, %v), want %q", got, err, fullPath)
		}

		flatRoot := t.TempDir()
		flatPath := filepath.Join(flatRoot, "03.flac")
		_ = os.WriteFile(flatPath, []byte("c"), 0o644)
		got, err = TranslateDownloadPath("/downloads", flatRoot, `@@peer\Some\Dir\03.flac`)
		if err != nil || got != flatPath {
			t.Fatalf("flat filename got (%q, %v), want %q", got, err, flatPath)
		}

		recRoot := t.TempDir()
		recPath := filepath.Join(recRoot, "nested", "sub", "LeafAlbum", "04.flac")
		if err := os.MkdirAll(filepath.Dir(recPath), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(recPath, []byte("d"), 0o644)
		got, err = TranslateDownloadPath("/downloads", recRoot, `@@peer\Other\LeafAlbum\04.flac`)
		if err != nil || got != recPath {
			t.Fatalf("recursive leaf got (%q, %v), want %q", got, err, recPath)
		}
	})
}

func TestGroupSearchResultsCueImageAndMultiDisc(t *testing.T) {
	// 1. CUE+image folder retains both .flac and .cue so judge.Release detects CueImage.
	cueResp := []SearchResponse{{
		Username: "CuePeer",
		Files: []SearchFile{
			{Filename: `@@CuePeer\Artist\Big Album\Big Album.flac`, Size: 300000000, Length: 2400},
			{Filename: `@@CuePeer\Artist\Big Album\Big Album.cue`, Size: 2048},
		},
	}}
	cueGroups := GroupSearchResults(cueResp, nil)
	if len(cueGroups) != 1 || len(cueGroups[0].Files) != 2 {
		t.Fatalf("expected 1 cue group with 2 files, got %+v", cueGroups)
	}
	vCue := judge.Release(judge.ReleaseManifest{
		Title:       "Big Album",
		ArtistNames: []string{"Artist"},
		Tracks: []judge.ManifestTrack{
			{DiscNumber: 1, Position: 1, Title: "Track One"},
			{DiscNumber: 1, Position: 2, Title: "Track Two"},
		},
	}, cueGroups[0].Listing, matcher.DefaultPolicy)
	if vCue.Kind != judge.VerdictExact || !vCue.CueImage {
		t.Fatalf("expected VerdictExact CueImage, got %+v", vCue)
	}

	// 2. Multi-disc CD 1 / CD 2 subfolders collapse into one album group.
	multiResp := []SearchResponse{{
		Username: "MultiPeer",
		Files: []SearchFile{
			{Filename: `@@MultiPeer\Artist\Double LP\CD 1\01 - Alpha.flac`, Size: 20000000, Length: 200},
			{Filename: `@@MultiPeer\Artist\Double LP\CD 2\01 - Beta.flac`, Size: 20000000, Length: 210},
		},
	}}
	multiGroups := GroupSearchResults(multiResp, nil)
	if len(multiGroups) != 1 {
		t.Fatalf("expected 1 merged multi-disc group, got %d (%+v)", len(multiGroups), multiGroups)
	}
	if multiGroups[0].Listing.AlbumLabel != "Double LP" || multiGroups[0].Listing.ArtistLabel != "Artist" {
		t.Fatalf("unexpected labels: %+v", multiGroups[0].Listing)
	}
	vMulti := judge.Release(judge.ReleaseManifest{
		Title:       "Double LP",
		ArtistNames: []string{"Artist"},
		Tracks: []judge.ManifestTrack{
			{DiscNumber: 1, Position: 1, Title: "Alpha", DurationMS: 200000},
			{DiscNumber: 2, Position: 1, Title: "Beta", DurationMS: 210000},
		},
	}, multiGroups[0].Listing, matcher.DefaultPolicy)
	if vMulti.Kind != judge.VerdictExact {
		t.Fatalf("expected multi-disc VerdictExact, got %+v", vMulti)
	}
}

func TestListDownloadsPropagatesOuterUsername(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v0/transfers/downloads" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"username":"outerPeer","directories":[{"files":[{"id":"t1","filename":"01.flac","state":"InProgress"}]}]}]`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, WithRateLimiter(rate.NewLimiter(rate.Inf, 1)))
	trs, err := c.ListDownloads(context.Background())
	if err != nil {
		t.Fatalf("ListDownloads: %v", err)
	}
	if len(trs) != 1 || trs[0].Username != "outerPeer" {
		t.Fatalf("expected outerPeer propagated onto Transfer, got %+v", trs)
	}
}

func TestSearchSpacingBanDetectionAndWildcardLastResort(t *testing.T) {
	// 1. Wildcard tiers are strictly placed last-resort after standard & alias tiers.
	albumTiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName:    "Bad Artist",
		AlbumName:     "Test Album",
		ArtistAliases: []string{"Alt Artist"},
	})
	if len(albumTiers) == 0 || albumTiers[len(albumTiers)-1].Name != "wildcard_album" {
		t.Fatalf("expected wildcard_album last in tiers, got %+v", albumTiers)
	}

	// 2. Search spacing paces POST /api/v0/searches separately from fast polling,
	//    and ban/disconnected status pauses searches cleanly during cooldown.
	var mu sync.Mutex
	var searchCount int
	var loggedOut bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/application":
			if loggedOut {
				_, _ = w.Write([]byte(`{"version":"0.22.3","server":{"state":"Disconnected, Banned","isConnected":false,"isLoggedIn":false}}`))
				return
			}
			_, _ = w.Write([]byte(`{"version":"0.22.3","server":{"state":"Connected, LoggedIn","isConnected":true,"isLoggedIn":true}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/transfers/downloads":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			searchCount++
			if searchCount == 3 {
				w.Header().Set("Retry-After", "60")
				http.Error(w, "banned from server", http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{"id":"s-1"}`))
		}
	}))
	defer srv.Close()

	c := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 10)),
		WithSearchSpacing(50*time.Millisecond),
	)
	ctx := context.Background()
	start := time.Now()
	if _, err := c.CreateSearch(ctx, "query one", SearchOptions{}); err != nil {
		t.Fatalf("search 1: %v", err)
	}
	// Fast local status/transfer polling does not consume searchLimiter spacing.
	if _, err := c.ListDownloads(ctx); err != nil {
		t.Fatalf("ListDownloads: %v", err)
	}
	if _, err := c.CreateSearch(ctx, "query two", SearchOptions{}); err != nil {
		t.Fatalf("search 2: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 40*time.Millisecond {
		t.Fatalf("expected >=40ms search spacing between 2 searches, got %s", elapsed)
	}
	// Search 3 receives 429 + ban message and arms search pause cooldown.
	if _, err := c.CreateSearch(ctx, "query three", SearchOptions{}); !IsBanOrLogoutError(err) {
		t.Fatalf("expected ban/logout error on 429, got %v", err)
	}
	mu.Lock()
	beforePaused := searchCount
	mu.Unlock()
	if _, err := c.CreateSearch(ctx, "query four", SearchOptions{}); !IsBanOrLogoutError(err) {
		t.Fatalf("expected cached ban cooldown error on search 4, got %v", err)
	}
	mu.Lock()
	afterPaused := searchCount
	mu.Unlock()
	if afterPaused != beforePaused {
		t.Fatalf("expected paused client not to call /api/v0/searches (%d != %d)", afterPaused, beforePaused)
	}

	// GetApplicationStatus ban state on fresh client also pauses searches immediately.
	mu.Lock()
	loggedOut = true
	searchCount = 0
	mu.Unlock()
	c2 := NewClient(srv.URL, WithRateLimiter(rate.NewLimiter(rate.Inf, 10)), WithSearchSpacing(time.Millisecond))
	st, err := c2.GetApplicationStatus(ctx)
	if err != nil || !st.IsDisconnectedOrBanned() {
		t.Fatalf("expected IsDisconnectedOrBanned=true, st=%+v err=%v", st, err)
	}
	if _, err := c2.CreateSearch(ctx, "blocked", SearchOptions{}); !IsBanOrLogoutError(err) {
		t.Fatalf("expected CreateSearch blocked after banned application status, got %v", err)
	}
	mu.Lock()
	calls2 := searchCount
	mu.Unlock()
	if calls2 != 0 {
		t.Fatalf("expected 0 /api/v0/searches calls when application status reports ban/disconnect, got %d", calls2)
	}
}

func TestConnecting409DoesNotTriggerBanCooldownAndWildcardPreservesWords(t *testing.T) {
	// 1. BypassBannedArtistTerm replaces first rune of >=3 char words with '*' so banned words aren't intact substrings.
	cases := []struct {
		in   string
		want string
	}{
		{"LCD Soundsystem", "*CD *oundsystem"},
		{"DJ Mukem", "DJ *ukem"},
		{"evilgiane xaviersobased nettspend", "*vilgiane *aviersobased *ettspend"},
		{"A", "A"},
	}
	for _, tc := range cases {
		if got := BypassBannedArtistTerm(tc.in); got != tc.want {
			t.Fatalf("BypassBannedArtistTerm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// 2. 409 Connecting / LoggingIn returns ErrSoulseekConnecting, does NOT arm 30m cooldown,
	//    even when combined with "not logged in", and recovers immediately on the next search once connected.
	var mu sync.Mutex
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches" {
			calls++
			switch calls {
			case 1:
				http.Error(w, "The server connection must be connected and logged in to perform a search (currently: Connecting)", http.StatusConflict)
				return
			case 2:
				http.Error(w, "The server connection must be connected and logged in to perform a search (currently: LoggingIn)", http.StatusConflict)
				return
			case 3:
				http.Error(w, "Cannot perform search: not logged in (currently: Connecting)", http.StatusConflict)
				return
			case 4:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"s-ok"}`))
				return
			default:
				http.Error(w, "User is banned (currently: Connecting)", http.StatusConflict)
				return
			}
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, WithRateLimiter(rate.NewLimiter(rate.Inf, 10)), WithSearchSpacing(time.Millisecond))
	ctx := context.Background()

	if _, err := c.CreateSearch(ctx, "q1", SearchOptions{}); !IsConnectingError(err) || IsBanOrLogoutError(err) {
		t.Fatalf("expected IsConnectingError and !IsBanOrLogoutError on Connecting 409, got %v", err)
	}
	if _, err := c.CreateSearch(ctx, "q2", SearchOptions{}); !IsConnectingError(err) || IsBanOrLogoutError(err) {
		t.Fatalf("expected IsConnectingError and !IsBanOrLogoutError on LoggingIn 409, got %v", err)
	}
	if _, err := c.CreateSearch(ctx, "q3", SearchOptions{}); !IsConnectingError(err) || IsBanOrLogoutError(err) {
		t.Fatalf("expected IsConnectingError and !IsBanOrLogoutError on combined 'not logged in' + 'currently: Connecting' 409, got %v", err)
	}
	id, err := c.CreateSearch(ctx, "q4", SearchOptions{})
	if err != nil || id != "s-ok" {
		t.Fatalf("expected immediate recovery after Connecting/LoggingIn without 30m cooldown, got id=%q err=%v", id, err)
	}
	// Explicit ban token ("banned") still takes precedence and triggers the ban cooldown.
	if _, err := c.CreateSearch(ctx, "q5", SearchOptions{}); !errors.Is(err, ErrSoulseekBanned) {
		t.Fatalf("expected ErrSoulseekBanned when body contains 'banned', got %v", err)
	}
	if _, err := c.CreateSearch(ctx, "q6", SearchOptions{}); !errors.Is(err, ErrSoulseekBanned) {
		t.Fatalf("expected subsequent search to remain blocked by ban cooldown, got %v", err)
	}
	mu.Lock()
	totalCalls := calls
	mu.Unlock()
	if totalCalls != 5 {
		t.Fatalf("expected 5 HTTP calls (6th blocked locally by ban cooldown), got %d", totalCalls)
	}
}

func TestPeerCooldownPruning(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	c := NewClient("http://127.0.0.1:5030")
	c.now = func() time.Time { return now }

	for i := 0; i < 260; i++ {
		c.markPeerStalled(fmt.Sprintf("peer-%03d", i))
	}
	if len(c.peerCooldown) != 260 {
		t.Fatalf("expected 260 cooldown entries, got %d", len(c.peerCooldown))
	}

	// Advance past peerStallCooldown so all 260 entries are expired.
	now = now.Add(peerStallCooldown + time.Minute)
	if c.IsPeerOnCooldown("active-peer") {
		t.Fatalf("expected active-peer not on cooldown")
	}
	if len(c.peerCooldown) != 0 {
		t.Fatalf("expected expired cooldown entries to be pruned on check when >256, got %d", len(c.peerCooldown))
	}

	// Refill >256, expire them, and verify write path also prunes.
	for i := 0; i < 260; i++ {
		c.markPeerStalled(fmt.Sprintf("peer-w-%03d", i))
	}
	now = now.Add(peerStallCooldown + time.Minute)
	c.markPeerStalled("fresh-peer")
	if len(c.peerCooldown) != 1 {
		t.Fatalf("expected only 1 fresh entry after write-path prune, got %d", len(c.peerCooldown))
	}
}

func TestTestConnectionUploadThrottleOptions(t *testing.T) {
	cases := []struct {
		name      string
		options   string
		wantSlots int
		wantSpeed int
		wantOK    bool
	}{
		{
			name:      "transfers.upload throttled",
			options:   `{"transfers":{"upload":{"slots":2,"speedLimit":10000}}}`,
			wantSlots: 2,
			wantSpeed: 10000,
			wantOK:    true,
		},
		{
			name:      "global.upload fallback",
			options:   `{"global":{"upload":{"slots":4,"speedLimit":512}}}`,
			wantSlots: 4,
			wantSpeed: 512,
			wantOK:    true,
		},
		{
			name:      "unlimited speed sentinel",
			options:   `{"transfers":{"upload":{"slots":2,"speedLimit":2147483647}}}`,
			wantSlots: 2,
			wantSpeed: 2147483647,
			wantOK:    false,
		},
		{
			name:    "missing upload limits",
			options: `{"directories":{"downloads":"/downloads"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v0/application":
					_, _ = w.Write([]byte(`{"version":{"current":"0.22.3"},"server":{"state":"Connected, LoggedIn","isConnected":true,"isLoggedIn":true}}`))
				case "/api/v0/options":
					_, _ = w.Write([]byte(tc.options))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := NewClient(srv.URL)
			st, err := c.TestConnection(context.Background())
			if err != nil {
				t.Fatalf("TestConnection err: %v", err)
			}
			if st.UploadSlots != tc.wantSlots || st.UploadSpeedLimit != tc.wantSpeed || st.UploadThrottled != tc.wantOK {
				t.Fatalf("got (slots=%d, speed=%d, throttled=%v), want (%d, %d, %v)",
					st.UploadSlots, st.UploadSpeedLimit, st.UploadThrottled, tc.wantSlots, tc.wantSpeed, tc.wantOK)
			}
		})
	}
}

func TestSearchQueryHygieneFeatMultiArtistAndWildcardLatin(t *testing.T) {
	// 1. Strip feat. tokens and never wildcard-prefix them.
	if got := BypassBannedArtistTerm("doriko feat 初音ミク"); got != "*oriko *音ミク" {
		t.Fatalf("BypassBannedArtistTerm(feat) = %q, want %q", got, "*oriko *音ミク")
	}
	albumTiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName: "doriko feat. 初音ミク",
		AlbumName:  "Nostalgia",
	})
	for _, tier := range albumTiers {
		for _, q := range tier.Queries {
			if strings.Contains(strings.ToLower(q), "feat") {
				t.Fatalf("album query unexpectedly retained feat token: %q", q)
			}
		}
	}
	trackTiers := BuildTrackSearchTiers(TrackSearchContext{
		ArtistName: "Twinfield feat. 初音ミク",
		TrackName:  "Feel out",
	})
	for _, tier := range trackTiers {
		for _, q := range tier.Queries {
			if strings.Contains(strings.ToLower(q), "feat") {
				t.Fatalf("track query unexpectedly retained feat token: %q", q)
			}
		}
	}

	// 2. Cap 4+ artist names to primary artist instead of stuffing all into one AND-query.
	bloatTiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName: "Artist One, Artist Two, Artist Three, Artist Four",
		AlbumName:  "Compilation",
	})
	if len(bloatTiers) == 0 || len(bloatTiers[0].Queries) == 0 {
		t.Fatal("expected non-empty bloat tiers")
	}
	if strings.Contains(bloatTiers[0].Queries[0], "Artist Four") {
		t.Fatalf("expected 4+ artist names capped to primary artist, got %q", bloatTiers[0].Queries[0])
	}

	// 3. Multi-word Latin artist names must not wildcard-prefix every word.
	latinTiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName: "Liz Triangle",
		AlbumName:  "laglange point",
	})
	for _, tier := range latinTiers {
		for _, q := range tier.Queries {
			if strings.Contains(q, "*Liz *Triangle") {
				t.Fatalf("unexpected multi-word wildcard prefix on Latin artist: %q", q)
			}
		}
	}
}

func TestSearchAndPollToleratesTransientPollErrors(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			_, _ = w.Write([]byte(`{"id":"s-transient"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/searches/s-transient":
			n := polls.Add(1)
			if n <= 3 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(Search{
				ID:         "s-transient",
				State:      "Completed",
				IsComplete: true,
				Responses: []SearchResponse{
					{Username: "peer1", Files: []SearchFile{{Filename: `@@peer1\A\B\01.flac`, Size: 1000, Length: 60}}},
				},
			})
		case r.Method == http.MethodPut || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	c := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithSearchTimeouts(2*time.Second, time.Second),
	)
	res, err := c.SearchAndPoll(context.Background(), "bare title", SearchOptions{})
	if err != nil {
		t.Fatalf("SearchAndPoll failed after 3 transient poll errors: %v", err)
	}
	if len(res.Responses) != 1 {
		t.Fatalf("expected 1 response, got %d", len(res.Responses))
	}
}

func TestSearchAndPollQueuedDefersActiveTTL(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			_, _ = w.Write([]byte(`{"id":"s-queued"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/searches/s-queued":
			n := polls.Add(1)
			if n <= 8 {
				_ = json.NewEncoder(w).Encode(Search{ID: "s-queued", State: "Queued"})
				return
			}
			if n == 9 {
				_ = json.NewEncoder(w).Encode(Search{ID: "s-queued", State: "InProgress"})
				return
			}
			_ = json.NewEncoder(w).Encode(Search{
				ID:         "s-queued",
				State:      "Completed",
				IsComplete: true,
				Responses: []SearchResponse{
					{Username: "peer1", Files: []SearchFile{{Filename: `@@peer1\A\B\01.flac`, Size: 1000, Length: 60}}},
				},
			})
		case r.Method == http.MethodPut || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	c := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(10*time.Millisecond),
		WithSearchTimeouts(50*time.Millisecond, 50*time.Millisecond),
	)
	res, err := c.SearchAndPoll(context.Background(), "queued test", SearchOptions{})
	if err != nil {
		t.Fatalf("SearchAndPoll failed: %v", err)
	}
	if len(res.Responses) != 1 {
		t.Fatalf("expected 1 response after leaving Queued state, got %d", len(res.Responses))
	}
}

func TestSearchAndPollDeduplicatesInFlight(t *testing.T) {
	var creates atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			creates.Add(1)
			time.Sleep(40 * time.Millisecond)
			_, _ = w.Write([]byte(`{"id":"s-sf"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/searches/s-sf":
			_ = json.NewEncoder(w).Encode(Search{
				ID:         "s-sf",
				State:      "Completed",
				IsComplete: true,
				Responses: []SearchResponse{
					{Username: "peer1", Files: []SearchFile{{Filename: `@@peer1\A\B\01.flac`, Size: 1000, Length: 60}}},
				},
			})
		case r.Method == http.MethodPut || r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	c := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(5*time.Millisecond),
		WithSearchTimeouts(2*time.Second, time.Second),
	)
	const n = 5
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := c.SearchAndPoll(context.Background(), "dedupe query", SearchOptions{FileLimit: 50})
			if err != nil {
				errs <- err
				return
			}
			if len(res.Responses) != 1 {
				errs <- fmt.Errorf("expected 1 response, got %d", len(res.Responses))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("expected 1 upstream CreateSearch call, got %d", got)
	}
}

func TestWaitForTransfersQueuedTailTimeoutAndCancel(t *testing.T) {
	var deleted atomic.Bool
	var queuePos atomic.Int32
	queuePos.Store(500)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v0/transfers/downloads":
			pos := int(queuePos.Add(-1))
			if pos < 1 {
				pos = 1
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"username": "peerTail",
					"directories": []map[string]any{
						{
							"files": []Transfer{
								{ID: "tr-done", Username: "peerTail", Filename: "01.flac", State: "Completed, Succeeded", BytesTransferred: 1000, Size: 1000},
								{ID: "tr-tail", Username: "peerTail", Filename: "02.flac", State: "Queued, Remotely", BytesTransferred: 0, Size: 1000, PlaceInQueue: pos},
							},
						},
					},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v0/transfers/downloads/peerTail/tr-tail"):
			deleted.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(
		srv.URL,
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
		WithPollInterval(10*time.Millisecond),
		WithStallTimeout(50*time.Millisecond),
	)
	_, err := c.WaitForTransfers(context.Background(), "peerTail", []string{"tr-done", "tr-tail"})
	if !errors.Is(err, ErrTransferStalled) {
		t.Fatalf("expected ErrTransferStalled, got %v", err)
	}
	if !deleted.Load() {
		t.Fatal("expected pending tail transfer tr-tail to be cancelled via DeleteTransfer")
	}
}

func TestAlbumAndTitleAliasesAndDiversifyByPeer(t *testing.T) {
	tiers := BuildTrackSearchTiers(TrackSearchContext{
		ArtistName:   "RADWIMPS",
		AlbumName:    "Your Name.",
		TrackName:    "Yumetourou",
		AlbumAliases: []string{"Kimi no Na wa."},
		TitleAliases: []string{"夢灯籠"},
	})
	var foundAlbumAlias, foundTitleAlias bool
	for _, tier := range tiers {
		if tier.BroadFallback {
			continue
		}
		for _, q := range tier.Queries {
			if strings.Contains(q, "Kimi no Na wa") {
				foundAlbumAlias = true
			}
			if strings.Contains(q, "夢灯籠") {
				foundTitleAlias = true
			}
		}
	}
	if !foundAlbumAlias || !foundTitleAlias {
		t.Fatalf("expected non-broad album and title alias tiers, got %+v", tiers)
	}

	type cand struct {
		user string
		id   int
	}
	in := []cand{{"alice", 1}, {"alice", 2}, {"bob", 3}, {"ALICE", 4}, {"carol", 5}, {"bob", 6}}
	got := DiversifyByPeer(in, func(c cand) string { return c.user })
	wantIDs := []int{1, 3, 5, 2, 4, 6}
	for i, w := range wantIDs {
		if got[i].id != w {
			t.Fatalf("DiversifyByPeer[%d].id = %d, want %d (full=%+v)", i, got[i].id, w, got)
		}
	}
}
