package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSetupRedirectsFSBrowseAndRestrictsOutsideRoots(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	fb := &fakeWebBackend{}
	guard := tagger.NewPathGuard([]string{dir}, nil)
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.setupPrompt = true

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+dir, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect during needSetup, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Once setup is complete, allowed root succeeds and outside root is 403.
	srv.setupPrompt = false
	recOK := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOK, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+dir, nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed root, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	var payload struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode fsBrowseResponse: %v", err)
	}
	if payload.Path != dir {
		t.Fatalf("expected current=%q, got %q", dir, payload.Path)
	}

	recOut := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOut, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+outside, nil))
	if recOut.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for outside root, got %d (%s)", recOut.Code, recOut.Body.String())
	}
}

func TestCleanupExpiredUploadSessionsTTL(t *testing.T) {
	staging := t.TempDir()
	sb := NewStoreBackend(context.Background(), nil, nil, nil, &tagger.PathGuard{WritableRoots: []string{staging}})
	sb.SetDirectoryConfig(DirectoryConfig{StagingRoot: staging})

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	origNow := app.UploadNowFn
	app.UploadNowFn = func() time.Time { return now }
	defer func() { app.UploadNowFn = origNow }()

	ctx := context.Background()
	writeBackdated := func(id, status string, updatedAt time.Time, payloadBytes int) {
		sess := &UploadSession{
			ID:        id,
			Status:    status,
			CreatedAt: updatedAt.Add(-time.Minute),
			UpdatedAt: updatedAt,
		}
		dir := filepath.Join(staging, ".uploads", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := sb.SaveUploadSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		sess.UpdatedAt = updatedAt
		raw, _ := json.Marshal(sess)
		if err := os.WriteFile(filepath.Join(dir, "session.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		sb.EvictUploadSessionCache(id)
		if payloadBytes > 0 {
			if err := os.WriteFile(filepath.Join(dir, "blob.bin"), make([]byte, payloadBytes), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Default TTL is 24h: 25h evicted, 23h kept.
	if app.UploadSessionTTL != 24*time.Hour {
		t.Fatalf("expected default UploadSessionTTL=24h, got %v", app.UploadSessionTTL)
	}
	writeBackdated("deadbeef25000000", "uploading", now.Add(-25*time.Hour), 0)
	writeBackdated("cafebabe23000000", "uploading", now.Add(-23*time.Hour), 0)

	// ListUploadSessions must NOT run cleanup.
	_ = sb.ListUploadSessions(ctx)
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "deadbeef25000000")); err != nil {
		t.Fatalf("ListUploadSessions should not evict expired sessions, got err=%v", err)
	}

	removed := sb.CleanupExpiredUploadSessions(ctx)
	if removed != 1 {
		t.Fatalf("expected 1 expired session removed, got %d", removed)
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "deadbeef25000000")); !os.IsNotExist(err) {
		t.Fatalf("expected 25h expired session dir to be deleted")
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "cafebabe23000000")); err != nil {
		t.Fatalf("expected 23h session dir to remain, got err=%v", err)
	}
}

func TestUploadDiskCapEvictionOrder(t *testing.T) {
	staging := t.TempDir()
	sb := NewStoreBackend(context.Background(), nil, nil, nil, &tagger.PathGuard{WritableRoots: []string{staging}})
	sb.SetDirectoryConfig(DirectoryConfig{StagingRoot: staging})

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	origNow := app.UploadNowFn
	app.UploadNowFn = func() time.Time { return now }
	defer func() { app.UploadNowFn = origNow }()

	ctx := context.Background()
	writeSess := func(id, status string, updatedAt time.Time, blobBytes int) {
		sess := &UploadSession{
			ID:        id,
			Status:    status,
			CreatedAt: updatedAt.Add(-time.Minute),
			UpdatedAt: updatedAt,
		}
		dir := filepath.Join(staging, ".uploads", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := sb.SaveUploadSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		sess.UpdatedAt = updatedAt
		raw, _ := json.Marshal(sess)
		if err := os.WriteFile(filepath.Join(dir, "session.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		sb.EvictUploadSessionCache(id)
		if err := os.WriteFile(filepath.Join(dir, "data.bin"), make([]byte, blobBytes), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	const blob = 100 << 10 // 100 KiB each
	writeSess("aaaa0000d00e0001", "done", now.Add(-3*time.Hour), blob)
	writeSess("bbbb0000e0000002", "error", now.Add(-2*time.Hour), blob)
	writeSess("cccc00001d1e0003", "uploading", now.Add(-4*time.Hour), blob)
	writeSess("dddd0000ac700004", "uploading", now.Add(-10*time.Minute), blob)

	// Cap allows ~250 KiB total; need 1 KiB => must evict oldest done/error first (even though idle uploading is older!).
	sb.SetUploadMaxDiskBytes(250 << 10)
	if err := sb.EnforceUploadDiskCap(ctx, 1<<10); err != nil {
		t.Fatalf("EnforceUploadDiskCap unexpectedly failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "aaaa0000d00e0001")); !os.IsNotExist(err) {
		t.Fatalf("expected oldest done session to be evicted first")
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "bbbb0000e0000002")); !os.IsNotExist(err) {
		t.Fatalf("expected error session to be evicted before idle uploading")
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "cccc00001d1e0003")); err != nil {
		t.Fatalf("expected idle uploading session to remain after done/error cleared space, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "dddd0000ac700004")); err != nil {
		t.Fatalf("expected active uploading session to remain, got err=%v", err)
	}

	// Tighter cap forces eviction of idle uploading (>1h), while active uploading (<1h) stays.
	sb.SetUploadMaxDiskBytes(150 << 10)
	if err := sb.EnforceUploadDiskCap(ctx, 1<<10); err != nil {
		t.Fatalf("EnforceUploadDiskCap (tier 2) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "cccc00001d1e0003")); !os.IsNotExist(err) {
		t.Fatalf("expected idle uploading (>1h) to be evicted under disk pressure")
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", "dddd0000ac700004")); err != nil {
		t.Fatalf("expected active uploading (<1h) to remain, got err=%v", err)
	}

	// If active upload alone exceeds cap, return error (507).
	sb.SetUploadMaxDiskBytes(50 << 10)
	if err := sb.EnforceUploadDiskCap(ctx, 1<<10); err == nil {
		t.Fatalf("expected error when active uploads fill disk cap")
	}
}

func TestGroupUploadTracksByAlbum(t *testing.T) {
	tracks := []UploadTrackPreview{
		{RelPath: "Artist/Album A/01.flac", Title: "A1", Artist: "Art", Album: "Album A", AlbumArtist: "Art", Track: 1, Disc: 1},
		{RelPath: "Artist/Album A/02.flac", Title: "A2", Artist: "Art", Album: "Album A", AlbumArtist: "Art", Track: 2, Disc: 1},
		{RelPath: "Artist/Album B/01.flac", Title: "B1", Artist: "Art", Album: "Album B", AlbumArtist: "Art", Track: 1, Disc: 1},
	}
	groups := GroupUploadTracksByAlbum(tracks)
	if len(groups) != 2 {
		t.Fatalf("expected 2 album groups, got %d", len(groups))
	}
	if groups[0].AlbumTitle != "Album A" || len(groups[0].Tracks) != 2 {
		t.Fatalf("unexpected first group: %+v", groups[0])
	}
	if groups[1].AlbumTitle != "Album B" || len(groups[1].Tracks) != 1 {
		t.Fatalf("unexpected second group: %+v", groups[1])
	}
}
