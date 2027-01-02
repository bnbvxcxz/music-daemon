package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestFetchCoverArtUsesDiskCacheBeforeRemoteCAA(t *testing.T) {
	stagingDir := t.TempDir()
	cacheDir := coverart.DiskCacheDir(stagingDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("mkdir cacheDir: %v", err)
	}
	const relMBID = "11111111-1111-1111-1111-111111111111"
	cachedBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}
	if err := os.WriteFile(filepath.Join(cacheDir, "cover-"+relMBID+".jpg"), cachedBytes, 0o644); err != nil {
		t.Fatalf("write cached cover: %v", err)
	}

	var remoteHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		remoteHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	w := NewWorker(Config{
		StagingRoot:     stagingDir,
		CoverArtBaseURL: srv.URL,
	}, nil, nil, nil, nil, nil, nil, tagger.NewPathGuard([]string{stagingDir}, nil), nil, nil, nil)

	got, ext, err := w.fetchCoverArt(context.Background(), domain.Release{MBID: relMBID})
	if err != nil {
		t.Fatalf("fetchCoverArt: %v", err)
	}
	if ext != ".jpg" || len(got) != len(cachedBytes) {
		t.Fatalf("unexpected cached cover result: ext=%q len=%d", ext, len(got))
	}
	if hits := remoteHits.Load(); hits != 0 {
		t.Fatalf("expected 0 remote CAA requests on disk-cache hit, got %d", hits)
	}
}
