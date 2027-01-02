package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestResponseWriterUnwrapAndUploadGzipExcluded(t *testing.T) {
	base := httptest.NewRecorder()
	sr := &statusRecorder{ResponseWriter: base, status: http.StatusOK}
	if sr.Unwrap() != base {
		t.Fatal("statusRecorder.Unwrap did not return underlying ResponseWriter")
	}
	grw := &gzipResponseWriter{ResponseWriter: sr, Writer: io.Discard}
	if grw.Unwrap() != sr {
		t.Fatal("gzipResponseWriter.Unwrap did not return underlying ResponseWriter")
	}

	for _, p := range []string{
		"/upload/session",
		"/upload/session/abc12345/chunk",
		"/upload/session/abc12345",
		"/upload/sessions",
	} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if shouldCompressHTTP(req, p) {
			t.Fatalf("expected shouldCompressHTTP(%q) = false", p)
		}
	}
}

func TestUploadSlowChunkThroughMiddlewareExceedsReadTimeout(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	httpSrv := &http.Server{
		Handler:     srv.Handler(),
		ReadTimeout: 50 * time.Millisecond,
	}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() { _ = httpSrv.Close() }()

	baseURL := "http://" + ln.Addr().String()
	client := httpclient.NewClient(5 * time.Second)

	// Create upload session.
	createReq, err := http.NewRequestWithContext(context.Background(), http.MethodPost, baseURL+"/upload/session", strings.NewReader(`{"files":[{"relpath":"slow.flac","size":10}]}`))
	if err != nil {
		t.Fatal(err)
	}
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := client.Do(createReq)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(createResp.Body)
		t.Fatalf("create session status = %d: %s", createResp.StatusCode, string(body))
	}
	var sess UploadSession
	if err := json.NewDecoder(createResp.Body).Decode(&sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	// Send chunk body slowly (>100ms, exceeding ReadTimeout: 50ms) with Accept-Encoding: gzip.
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("hello"))
		time.Sleep(140 * time.Millisecond)
		_, _ = pw.Write([]byte("world"))
		_ = pw.Close()
	}()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, fmt.Sprintf("%s/upload/session/%s/chunk?relpath=slow.flac&offset=0&total=10", baseURL, sess.ID), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 10
	req.Header.Set("Accept-Encoding", "gzip")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("slow chunk PUT failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("slow chunk PUT status = %d, want 200: %s", resp.StatusCode, string(body))
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected no Content-Encoding on upload chunk response, got %q", ce)
	}
	raw, err := os.ReadFile(filepath.Join(stagingRoot, ".uploads", sess.ID, "raw", "slow.flac"))
	if err != nil || string(raw) != "helloworld" {
		t.Fatalf("uploaded bytes = %q (err=%v), want helloworld", string(raw), err)
	}
}
