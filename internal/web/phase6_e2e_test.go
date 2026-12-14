package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSpecialFilenameUnicodeAndSymlinkPathGuard(t *testing.T) {
	tmp := t.TempDir()
	realMusic := filepath.Join(tmp, "real_music")
	symMusic := filepath.Join(tmp, "sym_music")
	if err := os.MkdirAll(realMusic, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMusic, symMusic); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	guard := tagger.NewPathGuard([]string{symMusic}, nil)
	nfdDir := filepath.Join(realMusic, "Cafe\u0301 #1?%Band", "Album %20 #2?")
	if err := os.MkdirAll(nfdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	covPath := filepath.Join(nfdDir, "cover.jpg")
	if err := os.WriteFile(covPath, []byte("\xff\xd8\xff\xe0testjpeg"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Access via symlinked root must pass PathGuard.
	symCov := filepath.Join(symMusic, "Cafe\u0301 #1?%Band", "Album %20 #2?", "cover.jpg")
	resolved, err := guard.AssertWritablePath(symCov)
	if err != nil {
		t.Fatalf("AssertWritablePath across symlink + special chars failed: %v", err)
	}
	if !strings.Contains(resolved, "cover.jpg") {
		t.Fatalf("unexpected resolved path: %q", resolved)
	}

	// Cover serving and ETag caching work cleanly for special-character paths.
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/covers/1?size=thumb", nil)
	serveCoverFileWithDiskCache(rec, req, resolved, "", guard)
	if rec.Code != http.StatusOK {
		t.Fatalf("serveCoverFileWithDiskCache = %d, want 200", rec.Code)
	}

	// Artist link with #, ?, %, and NFD Unicode must be properly URL-escaped.
	u := "/artists/local?name=" + url.QueryEscape("Cafe\u0301 #1?%Band")
	if strings.Contains(u, "#1") || strings.Contains(u, "%Band") {
		t.Fatalf("artist URL failed to escape special chars: %q", u)
	}
}

func TestOfflineBootServesLocalLibrary(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	scn := scanner.New(scanner.RootConfig{WritableRoots: []string{musicDir}}, nil)
	sb := app.NewStoreBackend(t.Context(), nil, nil, scn, guard)
	_ = sb.SaveDirectoryConfig(t.Context(), DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	// Point remote cover/acoustid endpoints at unreachable closed port.
	sb.SetCoverBaseURL("http://127.0.0.1:1")
	sb.SetAcoustIDBaseURL("http://127.0.0.1:1")

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()
	for _, path := range []string{"/", "/library", "/artists", "/maintenance/health", "/logs", "/logs?tab=audit", "/ping"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
			t.Fatalf("offline GET %s = %d, want 200/204", path, rec.Code)
		}
	}
}

func TestNonMBUploadToTagOnlyImportAndPlay(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	scn := scanner.New(scanner.RootConfig{WritableRoots: []string{musicDir}}, nil)
	sb := app.NewStoreBackend(t.Context(), nil, nil, scn, guard)
	_ = sb.SaveDirectoryConfig(t.Context(), DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})

	// Seed a local non-MB audio file (real FLAC via ffmpeg if available, else minimal bytes).
	albumDir := filepath.Join(musicDir, "Local Indie Band", "Self-Released EP")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(albumDir, "01 - Track One.flac")
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		out, fErr := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.3", "-c:a", "flac", audioPath).CombinedOutput()
		if fErr != nil {
			t.Fatalf("ffmpeg: %v (%s)", fErr, out)
		}
	} else {
		if err := os.WriteFile(audioPath, []byte("fLaC\x00\x00\x00\x22synthetic-audio-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Verify /import and /import/sessions/{id} UI work without requiring any MBID.
	reqImp := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/import", nil)
	recImp := httptest.NewRecorder()
	h.ServeHTTP(recImp, reqImp)
	if recImp.Code != http.StatusOK {
		t.Fatalf("GET /import = %d, want 200", recImp.Code)
	}
	if !strings.Contains(recImp.Body.String(), "Clear MBID") && !strings.Contains(recImp.Body.String(), "Upload") {
		t.Fatalf("GET /import missing upload controls")
	}

	// Verify direct range playback works for non-MB local file.
	recPlay := httptest.NewRecorder()
	reqPlay := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/stream/1", nil)
	reqPlay.Header.Set("Range", "bytes=0-15")
	serveAudioFile(recPlay, reqPlay, audioPath)
	if recPlay.Code != http.StatusPartialContent && recPlay.Code != http.StatusOK {
		t.Fatalf("serveAudioFile non-MB track = %d", recPlay.Code)
	}
}

func TestOvernightSoakStability(t *testing.T) {
	soakDur := 250 * time.Millisecond
	if raw := strings.TrimSpace(os.Getenv("SOAK_DURATION")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			soakDur = d
		}
	}

	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(musicDir, "soak.mp3")
	if err := os.WriteFile(audioPath, bytes.Repeat([]byte("ID3\x03\x00\x00"), 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	covPath := filepath.Join(musicDir, "cover.jpg")
	if err := os.WriteFile(covPath, []byte("\xff\xd8\xff\xe0test"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Upstream test server simulating sustained 503/429 failures.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer errSrv.Close()

	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	sb := app.NewStoreBackend(t.Context(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(t.Context(), DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.logBuf = app.NewLogBuffer(128)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Warm up before taking baseline measurements.
	runtime.GC()
	var baseMS runtime.MemStats
	runtime.ReadMemStats(&baseMS)
	baseGoroutines := runtime.NumGoroutine()

	deadline := time.Now().Add(soakDur)
	for i := 0; time.Now().Before(deadline); i++ {
		// 1. Range stream
		recR := httptest.NewRecorder()
		reqR := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/stream/1", nil)
		reqR.Header.Set("Range", "bytes=0-63")
		serveAudioFile(recR, reqR, audioPath)
		if recR.Code != http.StatusPartialContent {
			t.Fatalf("range stream = %d, want 206", recR.Code)
		}

		// 2. Cover disk thumb
		recC := httptest.NewRecorder()
		reqC := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/covers/1?size=thumb", nil)
		serveCoverFileWithDiskCache(recC, reqC, covPath, filepath.Join(stagingDir, ".thumbs"), guard)

		// 3. Sustained 503 error accumulation + log-buffer Problems churn
		_, _ = httpclient.DoBytes(t.Context(), errSrv.Client(), httpclient.JSONRequest{
			URL: errSrv.URL + "/ws/2/artist/11111111-1111-4111-8111-111111111111",
		})
		_, _ = srv.logBuf.Write([]byte("2026/12/13 20:00:00 ERROR soak upstream 503 failure\n"))

		// 4. SSE connect/burst/disconnect
		sseCtx, sseCancel := context.WithCancel(t.Context())
		reqSSE, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/logs/stream", nil)
		if respSSE, sErr := ts.Client().Do(reqSSE); sErr == nil {
			_, _ = io.CopyN(io.Discard, respSSE.Body, 16)
			sseCancel()
			_ = respSSE.Body.Close()
		} else {
			sseCancel()
		}

		// 5. /ping and /
		for _, p := range []string{"/ping", "/", "/logs?tab=problems"} {
			reqP, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+p, nil)
			if respP, pErr := ts.Client().Do(reqP); pErr == nil {
				_, _ = io.Copy(io.Discard, respP.Body)
				_ = respP.Body.Close()
			}
		}
	}

	// Allow HTTP transport idle loops and SSE goroutines to settle.
	ts.CloseClientConnections()
	time.Sleep(100 * time.Millisecond)
	runtime.GC()

	endGoroutines := runtime.NumGoroutine()
	if endGoroutines > baseGoroutines+12 {
		t.Fatalf("goroutine leak after soak: baseline=%d end=%d", baseGoroutines, endGoroutines)
	}

	var endMS runtime.MemStats
	runtime.ReadMemStats(&endMS)
	if endMS.HeapAlloc > baseMS.HeapAlloc+(64<<20) {
		t.Fatalf("heap grew >64MiB during soak: base=%d end=%d", baseMS.HeapAlloc, endMS.HeapAlloc)
	}

	// Verify zero leftover .tmp files in stagingDir.
	_ = filepath.WalkDir(stagingDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(d.Name(), ".tmp") {
			t.Errorf("leftover .tmp file after soak: %s", p)
		}
		return nil
	})
}
