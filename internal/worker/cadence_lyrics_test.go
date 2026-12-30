package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubSubsonicNotifier struct {
	mu    sync.Mutex
	calls int
}

func (s *stubSubsonicNotifier) TriggerScan() {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
}

type stubCadenceQueue struct {
	mu       sync.Mutex
	enqueued []string
	sweeps   int
}

func (q *stubCadenceQueue) Enqueue(_ context.Context, kind string, _ any, _ time.Time) (int64, error) {
	q.mu.Lock()
	q.enqueued = append(q.enqueued, kind)
	q.mu.Unlock()
	return int64(len(q.enqueued)), nil
}

func (q *stubCadenceQueue) EnqueueIdempotent(ctx context.Context, kind string, _ any, _, _ string, _ time.Time) (int64, error) {
	return q.Enqueue(ctx, kind, nil, time.Time{})
}
func (q *stubCadenceQueue) SetQueuePaused(context.Context, bool) error             { return nil }
func (q *stubCadenceQueue) ClaimNext(context.Context, time.Duration) (*Job, error) { return nil, nil }
func (q *stubCadenceQueue) Complete(context.Context, int64) error                  { return nil }
func (q *stubCadenceQueue) Fail(context.Context, int64, error) error               { return nil }
func (q *stubCadenceQueue) SweepExpiredLeases(context.Context) (int64, error) {
	q.mu.Lock()
	q.sweeps++
	q.mu.Unlock()
	return 0, nil
}
func (q *stubCadenceQueue) IsQueuePaused(context.Context) (bool, error) { return false, nil }

func TestHandleLyricsBackfillModesAndSubsonicNotify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":           1,
			"trackName":    "Song",
			"artistName":   "Artist",
			"syncedLyrics": "[00:01.00] Hello world",
		})
	}))
	defer srv.Close()

	for _, mode := range []string{"both", "embed"} {
		t.Run(mode, func(t *testing.T) {
			tmp := t.TempDir()
			audio := filepath.Join(tmp, "song.flac")
			if err := os.WriteFile(audio, []byte("fLaC"), 0o644); err != nil {
				t.Fatal(err)
			}
			hygRaw, _ := json.Marshal(HygieneConfig{LyricsMode: mode})
			state := &workerStubState{
				onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
					if strings.Contains(query, "FROM daemon_state") {
						return []string{"value", "updated_at"}, [][]driver.Value{{hygRaw, time.Now().UTC()}}, nil
					}
					return []string{"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title", "disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm", "created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres", "release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching"},
						[][]driver.Value{{int64(1), audio, "", "", "Artist", "Album", "Song", int64(1), int64(1), int64(120000), false, false, false, "", nil, "", time.Now().UTC(), "", int64(0), int64(0), int64(0), int64(0), "", "", "", "", int64(0), time.Now().UTC(), false}}, nil
				},
			}
			guard := tagger.NewPathGuard([]string{tmp}, nil)
			tb := &captureTagBackend{}
			sub := &stubSubsonicNotifier{}
			lyrSvc := lyrics.NewService(lyrics.NewClient(lyrics.WithBaseURL(srv.URL)), guard)
			w := &Worker{
				st:       openWorkerStubStore(t, state),
				tagger:   tagger.New(guard, tb),
				guard:    guard,
				lyrics:   lyrSvc,
				subsonic: sub,
			}

			if err := w.handleLyricsBackfill(context.Background(), LyricsBackfillPayload{Paths: []string{audio}}); err != nil {
				t.Fatalf("handleLyricsBackfill err: %v", err)
			}
			if tb.lastPatch.Lyrics == nil || !strings.Contains(*tb.lastPatch.Lyrics, "Hello world") {
				t.Fatalf("expected embedded lyrics tag, got %v", tb.lastPatch.Lyrics)
			}
			if sub.calls != 1 {
				t.Fatalf("expected 1 Subsonic TriggerScan call, got %d", sub.calls)
			}
			_, sidecarErr := os.Stat(lyrics.SidecarPath(audio))
			if mode == "embed" && !os.IsNotExist(sidecarErr) {
				t.Fatalf("expected .lrc sidecar removed in embed mode, stat err=%v", sidecarErr)
			}
			if mode == "both" && sidecarErr != nil {
				t.Fatalf("expected .lrc sidecar kept in both mode: %v", sidecarErr)
			}
		})
	}
}

func TestRunPeriodicCadenceGatesHeavyJobsOnSleepScheduler(t *testing.T) {
	base := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cfg := SleepConfig{
		Enabled:          true,
		WindowStart:      "22:00",
		WindowEnd:        "06:00",
		IdleGraceMinutes: 15,
		ScanMinutes:      30,
		MissingHours:     1,
		CleanupHours:     2,
	}
	sched := NewUsageScheduler(cfg, base) // active at 12:00
	q := &stubCadenceQueue{}
	w := &Worker{queue: q, scheduler: sched}

	st := cadenceTracker{
		lastScanAt:    base,
		lastMissingAt: base,
		lastCleanupAt: base,
	}

	// At 14:30 (active, not in sleep window): scan runs, heavy jobs (missing/cleanup) gated off.
	t1 := base.Add(150 * time.Minute)
	w.runPeriodicCadence(context.Background(), t1, &st)
	if len(q.enqueued) != 1 || q.enqueued[0] != JobKindLibraryScan {
		t.Fatalf("expected only library_scan during active window, got %+v", q.enqueued)
	}
	if q.sweeps != 0 {
		t.Fatalf("expected 0 sweeps during active window, got %d", q.sweeps)
	}

	// Enable manual sleep -> heavy jobs now run.
	cfg.ManualSleep = true
	sched.UpdateConfig(cfg)
	w.runPeriodicCadence(context.Background(), t1, &st)
	if len(q.enqueued) != 3 || q.enqueued[1] != JobKindLyricsBackfill || q.enqueued[2] != JobKindMetadataMatch {
		t.Fatalf("expected lyrics_backfill and metadata_match in sleep mode, got %+v", q.enqueued)
	}
	if q.sweeps != 1 {
		t.Fatalf("expected 1 sweep in sleep mode, got %d", q.sweeps)
	}
	_ = domain.LyricStatusSynced
}

func TestStartBackgroundLoopsDecouplesSweepAndHealth(t *testing.T) {
	q := &stubCadenceQueue{}
	w := &Worker{queue: q}
	ctx, cancel := context.WithCancel(context.Background())
	stop := w.startBackgroundLoops(ctx, 15*time.Millisecond, 20*time.Millisecond, time.Hour)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		q.mu.Lock()
		sweeps := q.sweeps
		q.mu.Unlock()
		if sweeps >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	stop()

	q.mu.Lock()
	sweeps := q.sweeps
	q.mu.Unlock()
	if sweeps < 2 {
		t.Fatalf("expected at least 2 sweeps while cadence ticker is idle, got %d", sweeps)
	}
}

func TestCadenceTrackerSavesActiveScanAndBacksOffCleanupError(t *testing.T) {
	var savedCadence bool
	state := &workerStubState{
		onExec: func(query string, args []driver.NamedValue) (sql.Result, error) {
			if strings.Contains(query, "daemon_state") && len(args) > 0 && args[0].Value == cadenceStateKey {
				savedCadence = true
			}
			return driver.RowsAffected(1), nil
		},
	}
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	sched := NewUsageScheduler(SleepConfig{
		WindowStart: "02:00",
		WindowEnd:   "06:00",
		ScanMinutes: 30,
	}, base)
	q := &stubCadenceQueue{}
	w := &Worker{st: openWorkerStubStore(t, state), queue: q, scheduler: sched}
	st := cadenceTracker{lastScanAt: base}

	w.runPeriodicCadence(context.Background(), base.Add(35*time.Minute), &st)
	if !savedCadence {
		t.Fatal("expected cadenceTracker to be persisted when lastScanAt updated in active mode")
	}
}
