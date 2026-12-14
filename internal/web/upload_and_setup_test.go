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

func TestSetupAllowsFSBrowseJSON(t *testing.T) {
	dir := t.TempDir()
	fb := &fakeWebBackend{}
	srv, err := NewServer(fb, nil)
	if err == nil {
		srv.setupPrompt = true
	}
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+dir, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 JSON during needSetup, got %d (%s)", rec.Code, rec.Body.String())
	}
	var payload struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("expected valid JSON from /api/fs/browse, got error %v: %s", err, rec.Body.String())
	}
	if payload.Path != dir {
		t.Fatalf("expected current=%q, got %q", dir, payload.Path)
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
	expired := &UploadSession{
		ID:        "deadbeef11111111",
		Status:    "uploading",
		CreatedAt: now.Add(-15 * time.Minute),
	}
	if err := sb.SaveUploadSession(ctx, expired); err != nil {
		t.Fatal(err)
	}
	// Backdate UpdatedAt in session.json to simulate 12 minutes of inactivity.
	expired.UpdatedAt = now.Add(-12 * time.Minute)
	rawExp, _ := json.Marshal(expired)
	_ = os.WriteFile(filepath.Join(staging, ".uploads", expired.ID, "session.json"), rawExp, 0o644)

	active := &UploadSession{
		ID:        "cafebabe22222222",
		Status:    "uploading",
		CreatedAt: now.Add(-5 * time.Minute),
	}
	if err := sb.SaveUploadSession(ctx, active); err != nil {
		t.Fatal(err)
	}

	removed := sb.CleanupExpiredUploadSessions(ctx)
	if removed != 1 {
		t.Fatalf("expected 1 expired session removed, got %d", removed)
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", expired.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected expired session dir to be deleted")
	}
	if _, err := os.Stat(filepath.Join(staging, ".uploads", active.ID)); err != nil {
		t.Fatalf("expected active session dir to remain, got err=%v", err)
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
