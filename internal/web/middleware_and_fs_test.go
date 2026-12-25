package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type countingRootsBackend struct {
	*fakeWebBackend
	writableCalls atomic.Int32
	writableOK    bool
	writableMsg   string
}

func (c *countingRootsBackend) RootsWritableStatus(_ context.Context) (bool, string) {
	c.writableCalls.Add(1)
	return c.writableOK, c.writableMsg
}

func TestRestoreLargeJSONThroughHandler(t *testing.T) {
	fb := &fakeWebBackend{}
	srv, err := NewServer(fb, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// Build a >2 MiB raw JSON backup payload (exceeds default 2 MiB MaxBytesReader).
	snap := BackupSnapshot{
		Version: 1,
		Artists: []ArtistRow{{
			Name: strings.Repeat("a", 2500<<10),
			Rule: domain.MonitoringRule{},
		}},
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	if len(raw) <= 2<<20 {
		t.Fatalf("expected payload > 2 MiB, got %d bytes", len(raw))
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
		t.Fatalf("POST /settings/restore (>2 MiB JSON) status = %d, body = %q", rec.Code, rec.Body.String())
	}
}

func TestFSBrowseDotDotAndReadOnlyRootThroughHandler(t *testing.T) {
	guard := tagger.NewPathGuard([]string{os.TempDir()}, nil)
	fb := &fakeWebBackend{guard: guard}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	t.Run("directory name containing .. is allowed while .. traversal segment is rejected", func(t *testing.T) {
		root := t.TempDir()
		bandDir := filepath.Join(root, "...And You Will Know Us")
		if err := os.MkdirAll(bandDir, 0o755); err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(bandDir), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("browse %q status = %d, body = %q", bandDir, rec.Code, rec.Body.String())
		}
		var resp fsBrowseResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.Path != bandDir {
			t.Fatalf("resp.Path = %q, want %q", resp.Path, bandDir)
		}

		reqTrav := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(root+"/../etc"), nil)
		recTrav := httptest.NewRecorder()
		h.ServeHTTP(recTrav, reqTrav)
		if recTrav.Code != http.StatusBadRequest {
			t.Fatalf("traversal path status = %d, want 400", recTrav.Code)
		}
	})

	t.Run("read-only root creates zero temp files and preserves child mtimes", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("chmod 0555 does not prevent writes when running as root")
		}
		root := t.TempDir()
		roRoot := filepath.Join(root, "readonly-root")
		childDir := filepath.Join(roRoot, "child-album")
		if err := os.MkdirAll(childDir, 0o755); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
		if err := os.Chtimes(childDir, past, past); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(childDir, 0o555); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roRoot, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(roRoot, 0o755)
			_ = os.Chmod(childDir, 0o755)
		})

		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(roRoot), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("browse read-only root status = %d, body = %q", rec.Code, rec.Body.String())
		}
		var resp fsBrowseResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if resp.Writable {
			t.Fatalf("expected Writable=false for chmod 0555 root %q", roRoot)
		}

		entries, err := os.ReadDir(childDir)
		if err != nil {
			t.Fatalf("ReadDir(childDir): %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected 0 files in childDir, got %d", len(entries))
		}
		info, err := os.Stat(childDir)
		if err != nil {
			t.Fatalf("Stat(childDir): %v", err)
		}
		if !info.ModTime().Equal(past) {
			t.Fatalf("childDir mtime changed from %v to %v", past, info.ModTime())
		}
	})
}

func TestRefreshRootsCacheNegativeTTL(t *testing.T) {
	cb := &countingRootsBackend{
		fakeWebBackend: &fakeWebBackend{},
		writableOK:     false,
		writableMsg:    "music_root is not writable",
	}
	srv, err := NewServer(cb, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx := context.Background()
	for i := 0; i < 5; i++ {
		w, reason, _ := srv.refreshRootsCache(ctx)
		if w || reason != "music_root is not writable" {
			t.Fatalf("call %d: got (%v, %q), want (false, %q)", i, w, reason, "music_root is not writable")
		}
	}
	if got := cb.writableCalls.Load(); got != 1 {
		t.Fatalf("RootsWritableStatus called %d times within negative-cache TTL, want 1", got)
	}
}
