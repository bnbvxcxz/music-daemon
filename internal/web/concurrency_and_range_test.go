package web

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type concurrencyTestBackend struct {
	*fakeWebBackend
	streamPath string
	deleted    atomic.Bool
	ignored    atomic.Bool
}

func (b *concurrencyTestBackend) TrackStreamPath(_ context.Context, id int64) (string, DownloaderConfig, string, error) {
	if b.streamPath != "" && id == 1 {
		return b.streamPath, DownloaderConfig{}, "Test Track", nil
	}
	return "", DownloaderConfig{}, "", sql.ErrNoRows
}

func (b *concurrencyTestBackend) SetNowPlaying(bool) {}

func (b *concurrencyTestBackend) DeleteTrack(_ context.Context, id int64) error {
	if id == 1 && b.deleted.CompareAndSwap(false, true) {
		return nil
	}
	return sql.ErrNoRows
}

func (b *concurrencyTestBackend) ToggleTrackIgnoreMBMatching(_ context.Context, _ int64) (bool, error) {
	return !b.ignored.Load(), nil
}

func (b *concurrencyTestBackend) MergeAlbums(_ context.Context, albums []domain.AlbumRef, _, _, _ string, _ bool) (int, error) {
	return len(albums), nil
}

func TestConcurrentDuplicateMutatingPOSTs(t *testing.T) {
	b := &concurrencyTestBackend{fakeWebBackend: &fakeWebBackend{}}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	type postCase struct {
		name string
		path string
		form url.Values
	}
	cases := []postCase{
		{
			name: "AddArtist",
			path: "/artists/add",
			form: url.Values{"mbid": {"11111111-1111-4111-8111-111111111111"}, "name": {"Concurrent Artist"}},
		},
		{
			name: "QueueUpgrades",
			path: "/maintenance/queue-upgrades",
		},
		{
			name: "MergeAlbums",
			path: "/library/albums/merge",
			form: url.Values{"album_ids": {"1", "2"}, "target_title": {"Merged"}},
		},
		{
			name: "ScanLibrary",
			path: "/library/scan",
		},
		{
			name: "ToggleIgnoreMB",
			path: "/tracks/1/toggle-ignore-mb",
		},
		{
			name: "DeleteTrack",
			path: "/tracks/1/delete",
		},
	}

	const workers = 8
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wg sync.WaitGroup
			errs := make(chan int, workers)
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					body := tc.form.Encode()
					req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, tc.path, strings.NewReader(body))
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Code >= 500 {
						errs <- rec.Code
					}
				}()
			}
			wg.Wait()
			close(errs)
			for code := range errs {
				t.Fatalf("%s returned HTTP %d under concurrent duplicate POSTs", tc.name, code)
			}
		})
	}
}

func requireWebBinary(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is required in CI: %v", name, err)
		}
		t.Skipf("%s not installed, skipping real-media check: %v", name, err)
	}
}

func TestStreamRangeSeekingAndTranscodeHeader(t *testing.T) {
	requireWebBinary(t, "ffmpeg")
	tmp := t.TempDir()
	audioPath := filepath.Join(tmp, "track #1%test.flac")
	out, fErr := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "flac", audioPath).CombinedOutput()
	if fErr != nil {
		t.Fatalf("ffmpeg fixture: %v (%s)", fErr, out)
	}

	b := &concurrencyTestBackend{fakeWebBackend: &fakeWebBackend{}, streamPath: audioPath}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Direct stream advertises Accept-Ranges: bytes.
	recFull := httptest.NewRecorder()
	h.ServeHTTP(recFull, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil))
	if recFull.Code != http.StatusOK {
		t.Fatalf("direct stream status = %d, want 200", recFull.Code)
	}
	if ar := recFull.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", ar)
	}

	// 2. Range request returns 206 Partial Content with exact byte slice.
	reqRange := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil)
	reqRange.Header.Set("Range", "bytes=0-15")
	recRange := httptest.NewRecorder()
	h.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("range stream status = %d, want 206", recRange.Code)
	}
	if cr := recRange.Header().Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-15/") {
		t.Fatalf("Content-Range = %q, want bytes 0-15/...", cr)
	}
	if recRange.Body.Len() != 16 {
		t.Fatalf("range body len = %d, want 16", recRange.Body.Len())
	}

	// 3. Transcoded stream returns Accept-Ranges: none.
	requireWebBinary(t, "ffmpeg")
	recTrans := httptest.NewRecorder()
	h.ServeHTTP(recTrans, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1?transcode=1", nil))
	if recTrans.Code != http.StatusOK {
		t.Fatalf("transcode stream status = %d, want 200", recTrans.Code)
	}
	if ar := recTrans.Header().Get("Accept-Ranges"); ar != "none" {
		t.Fatalf("transcode Accept-Ranges = %q, want none", ar)
	}
}

func TestLogsStreamSSEDisconnectNoGoroutineLeak(t *testing.T) {
	lb := app.NewLogBuffer(32)
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.logBuf = lb
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Warm up one cycle so stdlib HTTP transport/server pools settle.
	baseCtx, baseCancel := context.WithCancel(context.Background())
	req0, _ := http.NewRequestWithContext(baseCtx, http.MethodGet, ts.URL+"/logs/stream", nil)
	resp0, err := ts.Client().Do(req0)
	if err != nil {
		t.Fatal(err)
	}
	baseCancel()
	_ = resp0.Body.Close()
	time.Sleep(50 * time.Millisecond)
	runtime.GC()
	baseline := runtime.NumGoroutine()

	for i := 0; i < 6; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/logs/stream", nil)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		_ = resp.Body.Close()
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutine leak after SSE disconnects: baseline=%d current=%d", baseline, runtime.NumGoroutine())
}
