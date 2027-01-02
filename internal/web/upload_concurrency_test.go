package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestUploadConcurrentOutOfOrderChunksAndBatchedFlushes(t *testing.T) {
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
	h := srv.Handler()

	const (
		numChunks = 8
		chunkSize = 64 * 1024
		totalSize = numChunks * chunkSize
	)
	expected := make([]byte, totalSize)
	for i := range expected {
		expected[i] = byte((i*31 + 17) % 251)
	}

	createBody := fmt.Sprintf(`{"files":[{"relpath":"concurrent/track.bin","size":%d}]}`, totalSize)
	cRec := httptest.NewRecorder()
	h.ServeHTTP(cRec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session", strings.NewReader(createBody)))
	if cRec.Code != http.StatusOK {
		t.Fatalf("create session status = %d: %s", cRec.Code, cRec.Body.String())
	}
	var sess UploadSession
	if err := json.Unmarshal(cRec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	flushesBefore := sb.UploadSessionFlushCount()

	// Send 8 chunks concurrently in reverse/out-of-order sequence.
	order := []int{7, 2, 5, 0, 4, 1, 6, 3}
	var wg sync.WaitGroup
	errs := make(chan error, numChunks)
	for _, idx := range order {
		wg.Add(1)
		go func(chunkIdx int) {
			defer wg.Done()
			start := int64(chunkIdx * chunkSize)
			end := start + chunkSize
			reqURL := fmt.Sprintf("/upload/session/%s/chunk?relpath=concurrent/track.bin&offset=%d&total=%d", sess.ID, start, totalSize)
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, reqURL, bytes.NewReader(expected[start:end]))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("chunk %d status=%d body=%s", chunkIdx, rec.Code, rec.Body.String())
			}
		}(idx)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	flushesAfter := sb.UploadSessionFlushCount() - flushesBefore
	if flushesAfter >= numChunks {
		t.Fatalf("expected batched session.json flushes < %d chunks, got %d", numChunks, flushesAfter)
	}

	// Verify GET returns merged [{0, total}] and Done == true.
	gRec := httptest.NewRecorder()
	h.ServeHTTP(gRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/upload/session/"+sess.ID, nil))
	if gRec.Code != http.StatusOK {
		t.Fatalf("GET session status = %d: %s", gRec.Code, gRec.Body.String())
	}
	var got UploadSession
	if err := json.Unmarshal(gRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if len(got.Files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(got.Files))
	}
	f := got.Files[0]
	if !f.Done {
		t.Fatalf("expected Done == true, got %+v", f)
	}
	if f.ReceivedBytes != totalSize {
		t.Fatalf("ReceivedBytes = %d, want %d", f.ReceivedBytes, totalSize)
	}
	if len(f.Ranges) != 1 || f.Ranges[0].Start != 0 || f.Ranges[0].End != totalSize {
		t.Fatalf("Ranges = %+v, want [{0 %d}]", f.Ranges, totalSize)
	}

	// Verify exact byte match on disk.
	rawPath := filepath.Join(stagingRoot, ".uploads", sess.ID, "raw", "concurrent", "track.bin")
	diskBytes, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatalf("read uploaded file: %v", err)
	}
	if !bytes.Equal(diskBytes, expected) {
		t.Fatalf("uploaded file content mismatch (len=%d, want %d)", len(diskBytes), len(expected))
	}

	// Verify Shutdown flushes dirty state cleanly as well.
	if err := sb.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
