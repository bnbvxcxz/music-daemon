package lyrics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestServicePreservesELRCSidecarVerbatim(t *testing.T) {
	root := t.TempDir()
	track := filepath.Join(root, "Artist", "Album", "01 - Song.flac")
	if err := os.MkdirAll(filepath.Dir(track), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	elrc := "[00:10.00]<00:10.00>Word <00:10.50>one"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"syncedLyrics": elrc,
		})
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 5)))
	guard := tagger.NewPathGuard([]string{root}, nil)
	svc := NewService(cli, guard)

	res, err := svc.ProcessTrack(context.Background(), TrackInput{
		Path:       track,
		Artist:     "Artist",
		Title:      "Song",
		DurationMS: 180000,
	})
	if err != nil {
		t.Fatalf("ProcessTrack error: %v", err)
	}
	if !res.WroteSidecar || res.Status != domain.LyricStatusSynced {
		t.Fatalf("ProcessTrack = %+v, want WroteSidecar=true Status=synced", res)
	}
	raw, err := os.ReadFile(SidecarPath(track))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(raw)); got != elrc {
		t.Fatalf("sidecar content = %q, want exact eLRC %q", got, elrc)
	}
}

func TestNetEaseAndOVHClients(t *testing.T) {
	var neteaseForbidden atomic.Bool
	neSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if neteaseForbidden.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"songs": []map[string]any{
						{"id": 100, "name": "Song", "duration": 250000, "artists": []map[string]any{{"name": "Artist"}}},
						{"id": 200, "name": "Song", "duration": 181000, "artists": []map[string]any{{"name": "Artist"}}},
					},
				},
			})
		case "/song/lyric":
			if r.URL.Query().Get("id") != "200" {
				t.Fatalf("picked wrong NetEase song id query=%s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"lrc": map[string]any{
					"lyric": "[00:05.00]NetEase synced line",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer neSrv.Close()

	ne := NewNetEaseClient(WithNetEaseBaseURL(neSrv.URL), WithNetEaseRateLimiter(rate.NewLimiter(rate.Inf, 5)))
	res, err := ne.GetLyrics(context.Background(), LookupRequest{Artist: "Artist", Title: "Song", DurationMS: 180000})
	if err != nil {
		t.Fatalf("NetEase GetLyrics error: %v", err)
	}
	if res.Status != domain.LyricStatusSynced || !strings.Contains(res.SyncedLyrics, "NetEase synced line") {
		t.Fatalf("unexpected NetEase result: %+v", res)
	}

	neteaseForbidden.Store(true)
	_, err = ne.GetLyrics(context.Background(), LookupRequest{Artist: "Artist", Title: "Song", DurationMS: 180000})
	var se *httpclient.HTTPStatusError
	if !errors.As(err, &se) || !se.IsForbidden() {
		t.Fatalf("expected HTTPStatusError 403, got %v", err)
	}
	// Next call hits fast cooldown without hitting server.
	_, err = ne.GetLyrics(context.Background(), LookupRequest{Artist: "Artist", Title: "Song", DurationMS: 180000})
	if err == nil || !strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("expected cooldown error after 403, got %v", err)
	}

	ovhSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/Artist/Plain" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"lyrics": "Plain OVH verse"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ovhSrv.Close()

	ovh := NewOVHClient(WithOVHBaseURL(ovhSrv.URL), WithOVHRateLimiter(rate.NewLimiter(rate.Inf, 5)))
	ovhRes, err := ovh.GetLyrics(context.Background(), LookupRequest{Artist: "Artist", Title: "Plain"})
	if err != nil || ovhRes.Status != domain.LyricStatusPlain || ovhRes.PlainLyrics != "Plain OVH verse" {
		t.Fatalf("OVH GetLyrics = (%+v, %v)", ovhRes, err)
	}
}

type stubLyricsFetcher struct {
	calls int
	res   LookupResult
	err   error
}

func (f *stubLyricsFetcher) GetLyrics(context.Context, LookupRequest) (LookupResult, error) {
	f.calls++
	return f.res, f.err
}

func TestMultiProviderPriorityAndEnableToggle(t *testing.T) {
	p1 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusPlain, PlainLyrics: "Plain from p1"}}
	p2 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusSynced, SyncedLyrics: "[00:01.00]Synced from p2"}}
	p3 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusPlain, PlainLyrics: "Plain from p3"}}

	mp := NewMultiProvider(
		WithProviderFetcher(ProviderLRCLIB, p1),
		WithProviderFetcher(ProviderNetEase, p2),
		WithProviderFetcher(ProviderLyricsOVH, p3),
	)

	// LRCLIB returns plain, so NetEase is checked next and wins with synced.
	res, err := mp.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "T"})
	if err != nil || res.Status != domain.LyricStatusSynced || res.SyncedLyrics != "[00:01.00]Synced from p2" {
		t.Fatalf("got (%+v, %v), want synced from p2", res, err)
	}
	if p1.calls != 1 || p2.calls != 1 || p3.calls != 0 {
		t.Fatalf("unexpected provider call counts: p1=%d p2=%d p3=%d", p1.calls, p2.calls, p3.calls)
	}

	// Disable NetEase and put Lyrics.ovh ahead of LRCLIB -> Lyrics.ovh wins on plain fallback.
	mp.SetConfig(Config{
		Priority: []string{ProviderLyricsOVH, ProviderLRCLIB, ProviderNetEase},
		EnabledProviders: map[string]bool{
			ProviderLyricsOVH: true,
			ProviderLRCLIB:    true,
			ProviderNetEase:   false,
		},
	})
	p1.calls, p2.calls, p3.calls = 0, 0, 0
	res2, err := mp.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "T"})
	if err != nil || res2.Status != domain.LyricStatusPlain || res2.PlainLyrics != "Plain from p3" {
		t.Fatalf("got (%+v, %v), want plain from p3", res2, err)
	}
	if p2.calls != 0 {
		t.Fatalf("disabled NetEase provider must not be called, got %d calls", p2.calls)
	}
}

func TestTieredLyricsUpgradeNoDowngradeAndTimeoutSkip(t *testing.T) {
	if TierNone >= TierPlain || TierPlain >= TierSynced || TierSynced >= TierEnhanced {
		t.Fatal("unexpected tier ordering")
	}

	root := t.TempDir()
	track := filepath.Join(root, "Artist", "Album", "01 - Song.flac")
	if err := os.MkdirAll(filepath.Dir(track), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(track, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	synced := "[00:01.00]Synced line"
	elrc := "[00:01.00]<00:01.00>Enhanced <00:01.50>line"
	if err := os.WriteFile(SidecarPath(track), []byte(synced+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Provider 1 returns plain, Provider 2 returns synced, Provider 3 returns ELRC.
	p1 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusPlain, PlainLyrics: "Plain"}}
	p2 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusSynced, SyncedLyrics: synced}}
	p3 := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusSynced, SyncedLyrics: elrc}}
	mp := NewMultiProvider(
		WithProviderFetcher(ProviderLRCLIB, p1),
		WithProviderFetcher(ProviderNetEase, p2),
		WithProviderFetcher(ProviderLyricsOVH, p3),
	)

	guard := tagger.NewPathGuard([]string{root}, nil)
	svc := NewService(mp, guard)

	// UpgradePass=true should upgrade synced -> ELRC.
	res, err := svc.ProcessTrack(context.Background(), TrackInput{
		Path:        track,
		Artist:      "Artist",
		Title:       "Song",
		UpgradePass: true,
	})
	if err != nil || !res.WroteSidecar {
		t.Fatalf("expected ELRC upgrade write, got res=%+v err=%v", res, err)
	}
	raw, _ := os.ReadFile(SidecarPath(track))
	if got := strings.TrimSpace(string(raw)); got != elrc {
		t.Fatalf("sidecar = %q, want %q", got, elrc)
	}

	// Now suppose another track has synced and providers only return plain -> must NOT downgrade.
	track2 := filepath.Join(root, "Artist", "Album", "02 - Song.flac")
	_ = os.WriteFile(track2, []byte("flac"), 0o644)
	_ = os.WriteFile(SidecarPath(track2), []byte(synced+"\n"), 0o644)
	mpPlain := NewMultiProvider(
		WithProviderFetcher(ProviderLRCLIB, &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusPlain, PlainLyrics: "Plain"}}),
		WithProviderFetcher(ProviderNetEase, &stubLyricsFetcher{}),
		WithProviderFetcher(ProviderLyricsOVH, &stubLyricsFetcher{}),
	)
	svcPlain := NewService(mpPlain, guard)
	res2, err := svcPlain.ProcessTrack(context.Background(), TrackInput{
		Path:        track2,
		Artist:      "Artist",
		Title:       "Song",
		UpgradePass: true,
	})
	if err != nil || res2.WroteSidecar {
		t.Fatalf("expected no downgrade overwrite, got res=%+v err=%v", res2, err)
	}
	raw2, _ := os.ReadFile(SidecarPath(track2))
	if got := strings.TrimSpace(string(raw2)); got != synced {
		t.Fatalf("sidecar was overwritten: %q", got)
	}

	// Consecutive timeouts skip slow provider for subsequent tracks in batch.
	timeoutP := &stubLyricsFetcher{err: context.DeadlineExceeded}
	fastP := &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusNotFound}}
	mpTimeout := NewMultiProvider(
		WithProviderFetcher(ProviderLRCLIB, fastP),
		WithProviderFetcher(ProviderNetEase, &stubLyricsFetcher{res: LookupResult{Status: domain.LyricStatusNotFound}}),
		WithProviderFetcher(ProviderLyricsOVH, timeoutP),
	)
	for i := 0; i < 4; i++ {
		_, _ = mpTimeout.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "T"})
	}
	if timeoutP.calls != 2 {
		t.Fatalf("expected timed-out provider to be skipped after 2 consecutive timeouts, got %d calls", timeoutP.calls)
	}
}

func TestLyricsValidationAndWordBoundaries(t *testing.T) {
	// 1. LRCLIB search validates artistName/trackName.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`[{"trackName":"Wrong Track","artistName":"Wrong Artist","plainLyrics":"wrong"},{"trackName":"Pink","artistName":"Boris","plainLyrics":"right"}]`))
		case "/v1/AC%2FDC/Thunderstruck":
			w.WriteHeader(http.StatusBadRequest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	lrc := NewClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	res, err := lrc.fetchSearch(context.Background(), "Boris", "Pink", "", 0)
	if err != nil || res.PlainLyrics != "right" {
		t.Fatalf("fetchSearch = (%+v, %v), want 'right'", res, err)
	}

	// 2. NetEase word-boundary matching: "Ai" must not match "Rain".
	if netEaseArtistMatches([]struct {
		Name string `json:"name"`
	}{{Name: "Rain"}}, "Ai") {
		t.Fatal("expected 'Rain' not to match artist 'Ai'")
	}

	// 3. lyrics.ovh 400 on artist or title with '/' returns NotFound without error/cooldown.
	ovh := NewOVHClient(WithOVHBaseURL(srv.URL))
	ovh.httpClient = srv.Client()
	ovhRes, ovhErr := ovh.GetLyrics(context.Background(), LookupRequest{Artist: "AC/DC", Title: "Thunderstruck"})
	if ovhErr != nil || ovhRes.Status != domain.LyricStatusNotFound {
		t.Fatalf("lyricsovh AC/DC = (%+v, %v), want NotFound without error", ovhRes, ovhErr)
	}
	ovhTitleRes, ovhTitleErr := ovh.GetLyrics(context.Background(), LookupRequest{Artist: "Artist", Title: "Love/Hate"})
	if ovhTitleErr != nil || ovhTitleRes.Status != domain.LyricStatusNotFound {
		t.Fatalf("lyricsovh Love/Hate = (%+v, %v), want NotFound without error", ovhTitleRes, ovhTitleErr)
	}
}

func TestMultiProviderUnavailableAndNetEaseLRCLIBGuards(t *testing.T) {
	// 1. Single provider 429 does not return ErrAllProvidersUnavailable when another provider succeeds or returns NotFound.
	f429 := fetcherFunc(func(ctx context.Context, req LookupRequest) (LookupResult, error) {
		return LookupResult{}, &httpclient.HTTPStatusError{StatusCode: 429}
	})
	fNotFound := fetcherFunc(func(ctx context.Context, req LookupRequest) (LookupResult, error) {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	})
	mp := NewMultiProvider(
		WithInitialConfig(Config{
			Priority:         []string{ProviderLRCLIB, ProviderLyricsOVH},
			EnabledProviders: map[string]bool{ProviderLRCLIB: true, ProviderLyricsOVH: true, ProviderNetEase: false},
		}),
		WithProviderFetcher(ProviderLRCLIB, f429),
		WithProviderFetcher(ProviderLyricsOVH, fNotFound),
	)
	if _, err := mp.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "B"}); errors.Is(err, ErrAllProvidersUnavailable) {
		t.Fatalf("single provider 429 should not return ErrAllProvidersUnavailable, got %v", err)
	}

	// 2. All enabled providers 429 -> ErrAllProvidersUnavailable.
	mpAll := NewMultiProvider(
		WithInitialConfig(Config{
			Priority:         []string{ProviderLRCLIB, ProviderLyricsOVH},
			EnabledProviders: map[string]bool{ProviderLRCLIB: true, ProviderLyricsOVH: true, ProviderNetEase: false},
		}),
		WithProviderFetcher(ProviderLRCLIB, f429),
		WithProviderFetcher(ProviderLyricsOVH, f429),
	)
	if _, err := mpAll.GetLyrics(context.Background(), LookupRequest{Artist: "A", Title: "B"}); !errors.Is(err, ErrAllProvidersUnavailable) {
		t.Fatalf("expected ErrAllProvidersUnavailable, got %v", err)
	}

	// 3. pickNetEaseSong rejects empty Name or empty Artists.
	songs := []netEaseSong{
		{ID: 1, Name: "", Artists: []struct {
			Name string `json:"name"`
		}{{Name: "Artist"}}},
		{ID: 2, Name: "Song", Artists: nil},
	}
	if id := pickNetEaseSong(songs, LookupRequest{Artist: "Artist", Title: "Song"}); id != 0 {
		t.Fatalf("pickNetEaseSong = %d, want 0 for empty name/artists", id)
	}

	// 4. lrclibTrackMatches rejects mismatched title/artist/duration.
	if lrclibTrackMatches(lrclibTrack{ArtistName: "Other", TrackName: "Song", Duration: 200}, "Artist", "Song", 200) {
		t.Fatal("expected mismatched artist to be rejected")
	}
}

type fetcherFunc func(ctx context.Context, req LookupRequest) (LookupResult, error)

func (f fetcherFunc) GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error) {
	return f(ctx, req)
}
