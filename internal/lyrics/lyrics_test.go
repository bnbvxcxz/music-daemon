package lyrics

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestLRCLIBClientGetAndSearchFallback(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/get":
			track := r.URL.Query().Get("track_name")
			switch track {
			case "Synced Song":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"syncedLyrics": "[00:12.34]Hello world",
					"plainLyrics":  "Hello world",
				})
			case "Instrumental Piece":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"instrumental": true,
				})
			case "Search Fallback":
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/search":
			track := r.URL.Query().Get("track_name")
			if track == "Search Fallback" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					// 15s off: must be rejected by +/-5s tolerance.
					{"duration": 215, "syncedLyrics": "[00:01.00]Wrong duration"},
					// 3s off: within +/-5s tolerance.
					{"duration": 203, "plainLyrics": "Matched plain lyrics"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 10)),
	)
	ctx := context.Background()

	res1, err := client.GetLyrics(ctx, LookupRequest{Artist: "A", Title: "Synced Song", DurationMS: 180000})
	if err != nil || res1.Status != domain.LyricStatusSynced {
		t.Fatalf("Synced Song = (%+v, %v), want synced", res1, err)
	}
	// Cached hit must not increment HTTP counter.
	beforeHits := hits.Load()
	if _, err := client.GetLyrics(ctx, LookupRequest{Artist: "A", Title: "Synced Song", DurationMS: 180000}); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != beforeHits {
		t.Fatal("expected cached LRCLIB result without extra HTTP request")
	}

	res2, err := client.GetLyrics(ctx, LookupRequest{Artist: "A", Title: "Instrumental Piece", DurationMS: 120000})
	if err != nil || res2.Status != domain.LyricStatusInstrumental || !res2.Instrumental {
		t.Fatalf("Instrumental Piece = (%+v, %v), want instrumental", res2, err)
	}

	res3, err := client.GetLyrics(ctx, LookupRequest{Artist: "A", Title: "Search Fallback", DurationMS: 200000})
	if err != nil || res3.Status != domain.LyricStatusPlain || res3.PlainLyrics != "Matched plain lyrics" {
		t.Fatalf("Search Fallback = (%+v, %v), want plain matched lyrics", res3, err)
	}

	res4, err := client.GetLyrics(ctx, LookupRequest{Artist: "A", Title: "Unknown Song", DurationMS: 200000})
	if err != nil || res4.Status != domain.LyricStatusNotFound {
		t.Fatalf("Unknown Song = (%+v, %v), want not_found", res4, err)
	}
}

func TestParseLRCPreservesKaraokeWordTimestampsAndFormatsPlain(t *testing.T) {
	raw := "[offset:+500]\n[00:10.50]<00:10.50>Hello <00:11.00>world\n[00:12.00]<00:12.10>Hel<00:12.40>lo\n"
	parsed, ok := ParseLRC(raw)
	if !ok || !parsed.Synced || !parsed.Enhanced || parsed.OffsetMS != 500 {
		t.Fatalf("ParseLRC = (%+v, %v), want synced enhanced offset=500", parsed, ok)
	}
	if len(parsed.Lines) != 2 || parsed.Lines[0].StartMS != 10500 || parsed.Lines[0].Value != "<00:10.50>Hello <00:11.00>world" {
		t.Fatalf("parsed lines = %+v, want preserved eLRC word timestamps", parsed.Lines)
	}
	if got := parsed.Lines[0].PlainValue(); got != "Hello world" {
		t.Fatalf("PlainValue = %q, want %q", got, "Hello world")
	}
	if got := parsed.Lines[1].PlainValue(); got != "Hello" {
		t.Fatalf("syllable PlainValue = %q, want %q", got, "Hello")
	}
	if got := FormatPlainLyrics(raw); got != "Hello world\nHello" {
		t.Fatalf("FormatPlainLyrics = %q, want %q", got, "Hello world\\nHello")
	}

	// Plain lyrics bracketed section header must not be dropped as LRC metadata.
	plainRaw := "[ti:Track]\n[Verse 1: Intro]\nHello there\n"
	plainParsed, ok := ParseLRC(plainRaw)
	if !ok || plainParsed.Synced || len(plainParsed.Lines) != 2 || plainParsed.Lines[0].Value != "[Verse 1: Intro]" {
		t.Fatalf("plain ParseLRC = (%+v, %v)", plainParsed, ok)
	}
}

func TestServiceSidecarWriteReadOnlySkipAndCooldown(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")
	if err := os.MkdirAll(filepath.Join(musicDir, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(vgOstDir, "OST"), 0o755); err != nil {
		t.Fatal(err)
	}

	musicTrack := filepath.Join(musicDir, "Artist", "Album", "01 - Track.flac")
	if err := os.WriteFile(musicTrack, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	vgTrack := filepath.Join(vgOstDir, "OST", "01 - Theme.flac")
	if err := os.WriteFile(vgTrack, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkedVG := filepath.Join(musicDir, "Artist", "Album", "02 - Linked.flac")
	if err := os.Symlink(vgTrack, symlinkedVG); err != nil {
		t.Fatal(err)
	}

	var apiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/get" && r.URL.Query().Get("track_name") == "Track" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"syncedLyrics": "[00:05.00]Line one",
			})
			return
		}
		if r.URL.Path == "/get" && r.URL.Query().Get("track_name") == "Theme" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"plainLyrics": "Vocal theme lyrics",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	client := NewClient(WithBaseURL(srv.URL), WithRateLimiter(rate.NewLimiter(rate.Inf, 10)))
	guard := tagger.NewPathGuard([]string{musicDir}, []string{vgOstDir})
	svc := NewService(client, guard).
		WithNotFoundCooldown(7 * 24 * time.Hour).
		WithClock(func() time.Time { return now })

	ctx := context.Background()

	// 1. Writable /music track writes .lrc sidecar.
	res, err := svc.ProcessTrack(ctx, TrackInput{
		Path:       musicTrack,
		Artist:     "Artist",
		Title:      "Track",
		Album:      "Album",
		DurationMS: 180000,
	})
	if err != nil {
		t.Fatalf("ProcessTrack(music) error: %v", err)
	}
	if !res.WroteSidecar || res.Status != domain.LyricStatusSynced {
		t.Fatalf("ProcessTrack(music) = %+v, want WroteSidecar=true Status=synced", res)
	}
	if _, err := os.Stat(SidecarPath(musicTrack)); err != nil {
		t.Fatalf("expected .lrc sidecar on disk: %v", err)
	}

	// 2. Re-running uses local sidecar without hitting LRCLIB.
	callsBefore := apiCalls.Load()
	resCached, err := svc.ProcessTrack(ctx, TrackInput{Path: musicTrack, Artist: "Artist", Title: "Track"})
	if err != nil || resCached.WroteSidecar || resCached.Status != domain.LyricStatusSynced {
		t.Fatalf("re-run with sidecar = (%+v, %v)", resCached, err)
	}
	if apiCalls.Load() != callsBefore {
		t.Fatal("expected local .lrc sidecar to avoid LRCLIB call")
	}

	// 3. Read-only /vg-ost track never writes .lrc sidecar.
	resVG, err := svc.ProcessTrack(ctx, TrackInput{
		Path:     vgTrack,
		Artist:   "Composer",
		Title:    "Theme",
		ReadOnly: true,
	})
	if err != nil {
		t.Fatalf("ProcessTrack(vg-ost) error: %v", err)
	}
	if resVG.WroteSidecar || resVG.Status != domain.LyricStatusPlain {
		t.Fatalf("ProcessTrack(vg-ost) = %+v, want WroteSidecar=false Status=plain", resVG)
	}
	if _, err := os.Stat(SidecarPath(vgTrack)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sidecar unexpectedly written inside /vg-ost: %v", err)
	}

	// 4. Cooldown skips re-querying not_found tracks within 7 days.
	recentCheck := now.Add(-24 * time.Hour)
	callsBeforeCooldown := apiCalls.Load()
	resCooldown, err := svc.ProcessTrack(ctx, TrackInput{
		Path:           filepath.Join(musicDir, "Artist", "Album", "03 - Missing.flac"),
		Artist:         "Artist",
		Title:          "Missing",
		LyricStatus:    domain.LyricStatusNotFound,
		LyricCheckedAt: &recentCheck,
	})
	if err != nil || !resCooldown.Skipped || resCooldown.SkipReason != "not_found_cooldown" {
		t.Fatalf("cooldown check = (%+v, %v)", resCooldown, err)
	}
	if apiCalls.Load() != callsBeforeCooldown {
		t.Fatal("not_found cooldown failed to skip LRCLIB request")
	}
}

func TestRecordStatusUpdatesLibraryTracks(t *testing.T) {
	state := &lyricsStubDBState{}
	db := openLyricsStubDB(t, state)
	st := store.New(db)

	checkedAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	if err := RecordStatus(context.Background(), st, BackfillResult{
		Path:      "/music/Artist/Album/01.flac",
		Status:    domain.LyricStatusNotFound,
		CheckedAt: checkedAt,
	}); err != nil {
		t.Fatalf("RecordStatus error: %v", err)
	}
	if state.status != "not_found" || state.tier != "none" || state.path != "/music/Artist/Album/01.flac" {
		t.Fatalf("recorded state = %+v", state)
	}
}

type lyricsStubDBState struct {
	mu     sync.Mutex
	status string
	tier   string
	path   string
}

var (
	lyDriverOnce sync.Once
	lyStatesMu   sync.Mutex
	lyStates     = map[string]*lyricsStubDBState{}
)

func openLyricsStubDB(t *testing.T, state *lyricsStubDBState) *sql.DB {
	t.Helper()
	lyDriverOnce.Do(func() {
		sql.Register("lyrics-stub", &lyDriver{})
	})
	dsn := t.Name()
	lyStatesMu.Lock()
	lyStates[dsn] = state
	lyStatesMu.Unlock()

	db, err := sql.Open("lyrics-stub", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		lyStatesMu.Lock()
		delete(lyStates, dsn)
		lyStatesMu.Unlock()
	})
	return db
}

type lyDriver struct{}

func (d *lyDriver) Open(name string) (driver.Conn, error) {
	lyStatesMu.Lock()
	st := lyStates[name]
	lyStatesMu.Unlock()
	if st == nil {
		return nil, errors.New("missing state")
	}
	return &lyConn{state: st}, nil
}

type lyConn struct {
	state *lyricsStubDBState
}

func (c *lyConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *lyConn) Close() error                        { return nil }
func (c *lyConn) Begin() (driver.Tx, error)           { return &lyTx{}, nil }

func (c *lyConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if strings.Contains(q, "UPDATE library_tracks") && len(args) >= 3 {
		c.state.path, _ = args[0].Value.(string)
		c.state.status, _ = args[1].Value.(string)
	} else if strings.Contains(q, "track_lyrics_meta") && len(args) >= 2 {
		c.state.tier, _ = args[1].Value.(string)
	}
	return driver.RowsAffected(1), nil
}

type lyTx struct{}

func (t *lyTx) Commit() error   { return nil }
func (t *lyTx) Rollback() error { return nil }
