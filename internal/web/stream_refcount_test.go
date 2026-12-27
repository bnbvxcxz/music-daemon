package web

import (
	"bytes"
	"container/list"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type streamRefcountBackend struct {
	*fakeWebBackend
	streamPath string
	mu         sync.Mutex
	calls      []bool
	active     atomic.Bool
}

func (b *streamRefcountBackend) TrackStreamPath(_ context.Context, _ int64) (string, DownloaderConfig, string, error) {
	return b.streamPath, DownloaderConfig{}, "Refcount Track", nil
}

func (b *streamRefcountBackend) SetNowPlaying(active bool) {
	b.active.Store(active)
	b.mu.Lock()
	b.calls = append(b.calls, active)
	b.mu.Unlock()
}

type blockingResponseWriter struct {
	httptest.ResponseRecorder
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	w.once.Do(func() {
		close(w.started)
		<-w.release
	})
	return w.ResponseRecorder.Write(p)
}

func TestStreamTrackSetNowPlayingRefcount(t *testing.T) {
	tmp := t.TempDir()
	mp3Path := filepath.Join(tmp, "track.mp3")
	if err := os.WriteFile(mp3Path, bytes.Repeat([]byte{0xff, 0xfb, 0x90, 0x00}, 256), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &streamRefcountBackend{fakeWebBackend: &fakeWebBackend{}, streamPath: mp3Path}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := srv.Handler()
	w1 := &blockingResponseWriter{
		ResponseRecorder: *httptest.NewRecorder(),
		started:          make(chan struct{}),
		release:          make(chan struct{}),
	}
	r1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil)
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		h.ServeHTTP(w1, r1)
	}()
	<-w1.started

	if !b.active.Load() {
		t.Fatal("expected SetNowPlaying(true) while first stream is active")
	}

	r2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil)
	r2.Header.Set("Range", "bytes=0-63")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusPartialContent {
		t.Fatalf("second range status = %d, want 206", w2.Code)
	}
	if !b.active.Load() {
		t.Fatal("expected SetNowPlaying to remain true while first stream is still active")
	}

	close(w1.release)
	<-done1
	if b.active.Load() {
		t.Fatal("expected SetNowPlaying(false) after all streams finish")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) != 2 || !b.calls[0] || b.calls[1] {
		t.Fatalf("SetNowPlaying calls = %v, want [true false]", b.calls)
	}
}

func TestCoverThumbLRUAndPruneThrottle(t *testing.T) {
	coverThumbMu.Lock()
	coverThumbMap = make(map[string]*list.Element)
	coverThumbLRU = list.New()
	coverThumbBytes = 0
	coverThumbMu.Unlock()

	// Create a 400x400 PNG that triggers 300x300 JPEG thumbnail generation.
	img := image.NewRGBA(image.Rect(0, 0, 400, 400))
	for y := 0; y < 400; y++ {
		for x := 0; x < 400; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	raw := pngBuf.Bytes()

	got := getOrBuildCoverThumb("k1", func() ([]byte, error) { return raw, nil })
	if len(got) == 0 {
		t.Fatal("expected non-empty generated thumb")
	}
	// Second call must hit O(1) LRU cache without invoking loader.
	hit := getOrBuildCoverThumb("k1", func() ([]byte, error) {
		t.Fatal("loader should not run on LRU hit")
		return nil, nil
	})
	if !bytes.Equal(got, hit) {
		t.Fatal("expected cached thumb bytes on hit")
	}

	// Verify pruneThumbDir throttles within 30 minutes.
	dir := t.TempDir()
	tmpFile := filepath.Join(dir, "stale.tmp")
	if err := os.WriteFile(tmpFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	lastThumbPruneUnix.Store(0)
	pruneThumbDir(dir, 1024, time.Hour)
	if _, err := os.Stat(tmpFile); !os.IsNotExist(err) {
		t.Fatal("expected first pruneThumbDir to remove .tmp file")
	}
	tmpFile2 := filepath.Join(dir, "stale2.tmp")
	if err := os.WriteFile(tmpFile2, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	pruneThumbDir(dir, 1024, time.Hour)
	if _, err := os.Stat(tmpFile2); err != nil {
		t.Fatal("expected second pruneThumbDir within 30m to be throttled")
	}
}

func TestServeAudioFileTranscodeSaturationReturns503(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	// Fill transcodeSem completely.
	slots := cap(transcodeSem)
	for i := 0; i < slots; i++ {
		transcodeSem <- struct{}{}
	}
	defer func() {
		for i := 0; i < slots; i++ {
			<-transcodeSem
		}
	}()

	p := filepath.Join(t.TempDir(), "test.flac")
	_ = os.WriteFile(p, []byte("fLaC"), 0o644)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1?transcode=1", nil)
	w := httptest.NewRecorder()
	serveAudioFile(w, r, p)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when transcodeSem saturated, got %d", w.Code)
	}
}

func TestServerShutdownWaitsForThumbWriteWG(t *testing.T) {
	thumbWriteWG.Add(1)
	done := make(chan struct{})
	go func() {
		defer thumbWriteWG.Done()
		time.Sleep(40 * time.Millisecond)
		close(done)
	}()
	srv := &Server{}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("expected Server.Shutdown to wait for thumbWriteWG")
	}
}

func TestHandleLogsStreamExitsOnCancelStreams(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs/stream", nil)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		srv.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	srv.CancelStreams()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expected handleLogsStream to exit promptly on CancelStreams")
	}
}
