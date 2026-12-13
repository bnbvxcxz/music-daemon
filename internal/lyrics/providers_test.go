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
