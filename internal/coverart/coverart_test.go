package coverart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func TestRegistryPriorityAndMocks(t *testing.T) {
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"images":[{"image":"https://caa.test/front.jpg","front":true,"types":["Front"],"thumbnails":{"250":"https://caa.test/250.jpg"}}]}`))
	}))
	defer caaSrv.Close()

	itunesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"collectionName":"Dummy Album","artistName":"Dummy Artist","artworkUrl100":"https://itunes.test/100x100bb.jpg"}]}`))
	}))
	defer itunesSrv.Close()

	fanartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("api_key") != "secret-fanart-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"albums":{"rg-1":{"albumcover":[{"url":"https://fanart.test/cover.jpg","likes":"3"}]}}}`))
	}))
	defer fanartSrv.Close()

	deezerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"title":"Dummy Album","cover_xl":"https://deezer.test/1000.jpg","cover_medium":"https://deezer.test/250.jpg"}]}`))
	}))
	defer deezerSrv.Close()

	tmpDir := t.TempDir()
	trackPath := filepath.Join(tmpDir, "01 - Track.flac")
	if err := os.WriteFile(trackPath, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "cover.jpg"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry()
	reg.Register(&CAAProvider{Client: caaSrv.Client(), BaseURL: caaSrv.URL})
	reg.Register(&ITunesProvider{Client: itunesSrv.Client(), BaseURL: itunesSrv.URL})
	reg.Register(&FanartProvider{Client: fanartSrv.Client(), BaseURL: fanartSrv.URL})
	reg.Register(&DeezerProvider{Client: deezerSrv.Client(), BaseURL: deezerSrv.URL})
	reg.Register(&LocalSidecarProvider{})

	q := Query{
		ReleaseMBID:      "11111111-1111-1111-1111-111111111111",
		ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
		Artist:           "Dummy Artist",
		Album:            "Dummy Album",
		TrackPath:        trackPath,
	}

	// Default config: deezer is off, fanart has no key so off, caa + itunes + local return.
	cfg := DefaultConfig()
	cands := reg.Search(context.Background(), q, cfg)
	if len(cands) != 3 {
		t.Fatalf("expected 3 candidates (caa, itunes, local), got %d: %+v", len(cands), cands)
	}
	if cands[0].Provider != "caa" || cands[1].Provider != "itunes" || cands[2].Provider != "local" {
		t.Fatalf("unexpected priority order: %+v", cands)
	}
	if cands[1].URL != "https://itunes.test/1200x1200bb.jpg" || cands[1].Width != 0 {
		t.Fatalf("expected upgraded itunes 1200x1200 URL with 0 unprobed width, got %+v", cands[1])
	}

	// Enable fanart + deezer with custom priority.
	cfg2 := DefaultConfig()
	cfg2.Priority = []string{"deezer", "fanart", "itunes"}
	cfg2.EnabledProviders["deezer"] = true
	cfg2.FanartTVAPIKey = "secret-fanart-key"
	cands2 := reg.Search(context.Background(), q, cfg2)
	if len(cands2) < 4 {
		t.Fatalf("expected at least 4 candidates with deezer+fanart enabled, got %d", len(cands2))
	}
	if cands2[0].Provider != "deezer" || cands2[1].Provider != "fanart" {
		t.Fatalf("expected deezer then fanart first, got %+v", cands2)
	}
}

func TestQualityFilterRejectsLowResAndNonSquare(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MinResolution = 500
	cfg.MaxAspectRatioDiff = 1.15

	if passesQualityFilter(Candidate{Width: 400, Height: 400}, cfg) {
		t.Fatal("expected 400x400 to fail min resolution 500")
	}
	if passesQualityFilter(Candidate{Width: 1000, Height: 600}, cfg) {
		t.Fatal("expected 1000x600 to fail square aspect ratio check")
	}
	if !passesQualityFilter(Candidate{Width: 1000, Height: 1000}, cfg) {
		t.Fatal("expected 1000x1000 to pass quality filter")
	}
}

func TestNormalizeConfigDoesNotMutateCallerMapConcurrently(t *testing.T) {
	shared := map[string]bool{"deezer": true}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			norm := NormalizeConfig(Config{EnabledProviders: shared})
			if !norm.EnabledProviders["deezer"] || !norm.EnabledProviders["caa"] {
				t.Errorf("unexpected normalized providers: %+v", norm.EnabledProviders)
			}
		}()
	}
	wg.Wait()
	if len(shared) != 1 {
		t.Fatalf("shared caller map was mutated: %+v", shared)
	}
}

func TestRegistryForbiddenAndRateLimitCooldown(t *testing.T) {
	var caaCalls, itunesCalls atomic.Int32
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if caaCalls.Add(1) == 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"images":[{"image":"https://caa.test/front.jpg","front":true}]}`))
	}))
	defer caaSrv.Close()

	itunesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if itunesCalls.Add(1) == 1 {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"collectionName":"Alb","artworkUrl100":"https://itunes.test/100x100bb.jpg"}]}`))
	}))
	defer itunesSrv.Close()

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	reg := NewRegistry()
	reg.now = func() time.Time { return now }
	reg.Register(&CAAProvider{Client: caaSrv.Client(), BaseURL: caaSrv.URL})
	reg.Register(&ITunesProvider{Client: itunesSrv.Client(), BaseURL: itunesSrv.URL})

	cfg := DefaultConfig()
	cfg.Priority = []string{"caa", "itunes"}
	q := Query{
		ReleaseMBID:      "11111111-1111-1111-1111-111111111111",
		ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
		Artist:           "Art",
		Album:            "Alb",
	}

	if got := reg.Search(context.Background(), q, cfg); len(got) != 0 {
		t.Fatalf("expected 0 candidates on 403/429, got %+v", got)
	}
	if caaCalls.Load() != 1 {
		t.Fatalf("expected CAA 403 to abort before release-group fallback, calls=%d", caaCalls.Load())
	}
	// Immediate retry stays in cooldown without hammering either server.
	_ = reg.Search(context.Background(), q, cfg)
	if caaCalls.Load() != 1 || itunesCalls.Load() != 1 {
		t.Fatalf("expected cooldown to skip remote calls, caa=%d itunes=%d", caaCalls.Load(), itunesCalls.Load())
	}
	// After 2m, iTunes (Retry-After: 60s) recovers while CAA (15m 403 cooldown) remains blocked.
	now = now.Add(2 * time.Minute)
	cands := reg.Search(context.Background(), q, cfg)
	if len(cands) != 1 || cands[0].Provider != "itunes" || caaCalls.Load() != 1 {
		t.Fatalf("expected itunes recovery while caa remains in 403 cooldown, cands=%+v caaCalls=%d", cands, caaCalls.Load())
	}
}

func TestCAAProviderPreferredReleaseMBIDsAnd403FailFast(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/release/pref-2":
			_, _ = w.Write([]byte(`{"images":[{"image":"https://caa.test/digital-front.jpg","front":true}]}`))
		case "/release/forbid-1":
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := &CAAProvider{Client: srv.Client(), BaseURL: srv.URL}
	cands, err := p.Search(context.Background(), Query{
		PreferredReleaseMBIDs: []string{"pref-1", "pref-1", "pref-2", "pref-3", "pref-4", "pref-5", "pref-6"},
		ReleaseMBID:           "fallback-rel",
		ReleaseGroupMBID:      "fallback-rg",
	}, DefaultConfig())
	if err != nil || len(cands) != 1 || cands[0].URL != "https://caa.test/digital-front.jpg" {
		t.Fatalf("expected pref-2 hit, got cands=%+v err=%v", cands, err)
	}
	if len(paths) != 2 || paths[0] != "/release/pref-1" || paths[1] != "/release/pref-2" {
		t.Fatalf("expected deduplicated preferred MBIDs tried before fallback, got paths=%v", paths)
	}

	paths = nil
	_, err = p.Search(context.Background(), Query{
		PreferredReleaseMBIDs: []string{"forbid-1", "pref-2"},
		ReleaseGroupMBID:      "fallback-rg",
	}, DefaultConfig())
	if err == nil {
		t.Fatal("expected 403 error from Search")
	}
	if len(paths) != 1 {
		t.Fatalf("expected 403 to fail fast on first preferred MBID without extra calls, paths=%v", paths)
	}
}

func TestCAAProviderSlowRedirectTimeout(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/release/") {
			http.Redirect(w, r, srv.URL+"/slow-archive", http.StatusFound)
			return
		}
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	p := &CAAProvider{
		Client:  httpclient.NewClient(60 * time.Millisecond),
		BaseURL: srv.URL,
	}
	cands, err := p.Search(context.Background(), Query{ReleaseMBID: "11111111-1111-4111-8111-111111111111"}, DefaultConfig())
	if err == nil || len(cands) != 0 {
		t.Fatalf("expected timeout error across slow 302 redirect, got cands=%d err=%v", len(cands), err)
	}
}

type stubCoverProv struct {
	id string
	fn func(ctx context.Context) ([]Candidate, error)
}

func (s *stubCoverProv) ID() string          { return s.id }
func (s *stubCoverProv) Name() string        { return s.id }
func (s *stubCoverProv) Enabled(Config) bool { return true }
func (s *stubCoverProv) Search(ctx context.Context, _ Query, _ Config) ([]Candidate, error) {
	return s.fn(ctx)
}

func TestRegistrySearchHedgedAndDegradedOrder(t *testing.T) {
	reg := NewRegistry()
	var secondCanceled atomic.Bool
	reg.Register(&stubCoverProv{
		id: "p1",
		fn: func(_ context.Context) ([]Candidate, error) {
			time.Sleep(50 * time.Millisecond)
			return []Candidate{{URL: "https://p1.test/c.jpg", Provider: "p1", Width: 1200, Height: 1200}}, nil
		},
	})
	reg.Register(&stubCoverProv{
		id: "p2",
		fn: func(ctx context.Context) ([]Candidate, error) {
			<-ctx.Done()
			secondCanceled.Store(true)
			return nil, ctx.Err()
		},
	})
	cfg := DefaultConfig()
	cfg.Priority = []string{"p1", "p2"}
	cands := reg.SearchHedged(t.Context(), Query{Artist: "A", Album: "B"}, cfg)
	if len(cands) != 1 || cands[0].Provider != "p1" {
		t.Fatalf("SearchHedged = %+v, want p1 only", cands)
	}

	// Simulate p1 degrading with 4 failures so p2 moves ahead.
	for i := 0; i < 4; i++ {
		reg.recordProviderOutcome("p1", false, 50*time.Millisecond)
	}
	ordered := reg.orderedProviders(cfg)
	if len(ordered) != 2 || ordered[0].ID() != "p2" {
		t.Fatalf("expected degraded p1 to sort after healthy p2, got %v", ordered)
	}
	_ = secondCanceled.Load()
}

func TestCoverArtThirdPartyVerificationAndNonFrontFilter(t *testing.T) {
	// FilterPrimaryAlbumCovers must not drop iTunes/Deezer albums titled "Back in Black" or "Sticker".
	cands := []Candidate{
		{Provider: "itunes", Label: "Back in Black", URL: "https://ex/1.jpg"},
		{Provider: "deezer", Label: "Sticker", URL: "https://ex/2.jpg"},
		{Provider: "caa", Label: "Booklet", URL: "https://ex/3.jpg"},
		{Provider: "caa", Label: "Front", URL: "https://ex/4.jpg"},
	}
	filtered := FilterPrimaryAlbumCovers(cands)
	if len(filtered) != 3 {
		t.Fatalf("FilterPrimaryAlbumCovers = %+v, want 3 items (only CAA Booklet dropped)", filtered)
	}

	// iTunes/Deezer mismatch rejection and zero unknown dimensions.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"results":[{"artistName":"Wrong Artist","collectionName":"Wrong Album","artworkUrl100":"https://ex/100x100bb.jpg"},{"artistName":"Boris","collectionName":"Pink","artworkUrl100":"https://ex/ok/100x100bb.jpg"}]}`))
		case "/search/album":
			_, _ = w.Write([]byte(`{"data":[{"title":"Pink","cover_xl":"https://ex/dz.jpg","artist":{"name":"Boris"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	it := &ITunesProvider{Client: srv.Client(), BaseURL: srv.URL}
	itCands, err := it.Search(context.Background(), Query{Artist: "Boris", Album: "Pink"}, DefaultConfig())
	if err != nil || len(itCands) != 1 || itCands[0].Width != 0 || itCands[0].Height != 0 {
		t.Fatalf("ITunesProvider.Search = (%+v, %v), want 1 verified match with 0x0 dims", itCands, err)
	}

	dz := &DeezerProvider{Client: srv.Client(), BaseURL: srv.URL}
	dzCands, err := dz.Search(context.Background(), Query{Artist: "Boris", Album: "Pink"}, DefaultConfig())
	if err != nil || len(dzCands) != 1 || dzCands[0].Width != 0 || dzCands[0].Height != 0 {
		t.Fatalf("DeezerProvider.Search = (%+v, %v), want 1 verified match with 0x0 dims", dzCands, err)
	}
}
