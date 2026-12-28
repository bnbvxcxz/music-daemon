package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type uploadReviewTestBackend struct {
	*fakeWebBackend
	uploadRoot string
}

func (u *uploadReviewTestBackend) UploadRoot(_ context.Context) string {
	return u.uploadRoot
}

func (u *uploadReviewTestBackend) SaveUploadSession(_ context.Context, sess *UploadSession) error {
	sess.UpdatedAt = app.UploadNowFn()
	dir := filepath.Join(u.uploadRoot, sess.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "session.json"), data, 0o644)
}

func (u *uploadReviewTestBackend) LoadUploadSession(_ context.Context, id string) (*UploadSession, error) {
	data, err := os.ReadFile(filepath.Join(u.uploadRoot, id, "session.json"))
	if err != nil {
		return nil, err
	}
	var sess UploadSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

func (u *uploadReviewTestBackend) ListUploadSessions(ctx context.Context) []UploadSession {
	entries, err := os.ReadDir(u.uploadRoot)
	if err != nil {
		return nil
	}
	var out []UploadSession
	for _, e := range entries {
		if e.IsDir() {
			if sess, err := u.LoadUploadSession(ctx, e.Name()); err == nil {
				out = append(out, *sess)
			}
		}
	}
	return out
}

func TestUploadQueueAndDedicatedReviewPage(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	uploadRoot := filepath.Join(stagingDir, ".uploads")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(uploadRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	fb := &uploadReviewTestBackend{
		fakeWebBackend: &fakeWebBackend{},
		uploadRoot:     uploadRoot,
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	sess := &UploadSession{
		ID:        "deadbeef1234",
		Status:    "ready",
		Message:   "Uploaded — ready for review (2 track(s) across 2 album(s))",
		CreatedAt: time.Now().UTC(),
		Tracks: []UploadTrackPreview{
			{RelPath: "AlbumA/01.flac", Title: "Track A", Artist: "Artist A", Album: "Album A", AlbumArtist: "Artist A", Disc: 1, Track: 1},
			{RelPath: "AlbumB/01.flac", Title: "Track B", Artist: "Artist B", Album: "Album B", AlbumArtist: "Artist B", Disc: 1, Track: 1},
		},
		AlbumGroups: []UploadAlbumGroup{
			{Key: "artist a||album a", AlbumTitle: "Album A", AlbumArtist: "Artist A", Tracks: []UploadTrackPreview{{RelPath: "AlbumA/01.flac", Title: "Track A", Artist: "Artist A", Album: "Album A", AlbumArtist: "Artist A", Disc: 1, Track: 1}}},
			{Key: "artist b||album b", AlbumTitle: "Album B", AlbumArtist: "Artist B", Tracks: []UploadTrackPreview{{RelPath: "AlbumB/01.flac", Title: "Track B", Artist: "Artist B", Album: "Album B", AlbumArtist: "Artist B", Disc: 1, Track: 1}}},
		},
		TotalTracks: 2,
	}
	if err := fb.SaveUploadSession(context.Background(), sess); err != nil {
		t.Fatal(err)
	}

	// 1. /import does not embed review wizard and links Open -> /import/sessions/{id}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /import status=%d", rec.Code)
	}
	impBody := rec.Body.String()
	if strings.Contains(impBody, `id="wizard-step-2"`) || strings.Contains(impBody, "2. Review Albums") {
		t.Fatalf("GET /import must not embed review wizard")
	}
	if !strings.Contains(impBody, `href="/import/sessions/deadbeef1234"`) {
		t.Fatalf("GET /import missing /import/sessions/deadbeef1234 link")
	}
	if !strings.Contains(impBody, "Uploaded — ready for review") {
		t.Fatalf("GET /import missing ready status message")
	}

	// 2. /import/sessions returns partial table rows
	partRec := httptest.NewRecorder()
	h.ServeHTTP(partRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import/sessions", nil))
	if partRec.Code != http.StatusOK {
		t.Fatalf("GET /import/sessions status=%d", partRec.Code)
	}
	if !strings.Contains(partRec.Body.String(), "deadbeef1234") {
		t.Fatalf("GET /import/sessions missing session row")
	}

	// 3. /import/sessions/{id} renders dedicated review page without AcoustID auto-identification
	revRec := httptest.NewRecorder()
	h.ServeHTTP(revRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import/sessions/deadbeef1234", nil))
	if revRec.Code != http.StatusOK {
		t.Fatalf("GET /import/sessions/deadbeef1234 status=%d", revRec.Code)
	}
	revBody := revRec.Body.String()
	for _, want := range []string{"Review Upload Session", "Import All Albums", "dismissUploadAlbumCard", "startSingleAlbumImport", "searchGroupMB", `id="wiz-mode"`} {
		if !strings.Contains(revBody, want) {
			t.Fatalf("GET /import/sessions/deadbeef1234 missing %q", want)
		}
	}
	if strings.Contains(revBody, "identifyUploadTracks") {
		t.Fatalf("GET /import/sessions/deadbeef1234 must not include AcoustID auto-fingerprinting")
	}

	// 4. Remove first album -> 1 album remains
	remReq1 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session/deadbeef1234/remove-album", bytes.NewBufferString(`{"key":"artist a||album a","relpaths":["AlbumA/01.flac"]}`))
	remReq1.Header.Set("Content-Type", "application/json")
	remRec1 := httptest.NewRecorder()
	h.ServeHTTP(remRec1, remReq1)
	if remRec1.Code != http.StatusOK {
		t.Fatalf("POST remove-album 1 status=%d: %s", remRec1.Code, remRec1.Body.String())
	}
	var remResp1 struct {
		OK              bool `json:"ok"`
		Discarded       bool `json:"discarded"`
		RemainingAlbums int  `json:"remaining_albums"`
	}
	if err := json.Unmarshal(remRec1.Body.Bytes(), &remResp1); err != nil {
		t.Fatal(err)
	}
	if !remResp1.OK || remResp1.Discarded || remResp1.RemainingAlbums != 1 {
		t.Fatalf("unexpected remove-album 1 response: %+v", remResp1)
	}

	// 5. Remove last album -> session discarded
	remReq2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session/deadbeef1234/remove-album", bytes.NewBufferString(`{"key":"artist b||album b","relpaths":["AlbumB/01.flac"]}`))
	remReq2.Header.Set("Content-Type", "application/json")
	remRec2 := httptest.NewRecorder()
	h.ServeHTTP(remRec2, remReq2)
	if remRec2.Code != http.StatusOK {
		t.Fatalf("POST remove-album 2 status=%d: %s", remRec2.Code, remRec2.Body.String())
	}
	var remResp2 struct {
		OK              bool   `json:"ok"`
		Discarded       bool   `json:"discarded"`
		RemainingAlbums int    `json:"remaining_albums"`
		Redirect        string `json:"redirect"`
	}
	if err := json.Unmarshal(remRec2.Body.Bytes(), &remResp2); err != nil {
		t.Fatal(err)
	}
	if !remResp2.OK || !remResp2.Discarded || remResp2.RemainingAlbums != 0 || remResp2.Redirect != "/import" {
		t.Fatalf("unexpected remove-album 2 response: %+v", remResp2)
	}
	if _, err := os.Stat(filepath.Join(uploadRoot, "deadbeef1234")); !os.IsNotExist(err) {
		t.Fatalf("expected discarded session directory to be removed")
	}
}

func TestApplyFingerprintSessionUpdatesPreservesUserEdits(t *testing.T) {
	tmp := t.TempDir()
	uploadRoot := filepath.Join(tmp, ".uploads")
	if err := os.MkdirAll(uploadRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	fb := &uploadReviewTestBackend{
		fakeWebBackend: &fakeWebBackend{},
		uploadRoot:     uploadRoot,
	}
	srv, err := NewServer(fb, tagger.NewPathGuard([]string{tmp}, nil))
	if err != nil {
		t.Fatal(err)
	}
	// Latest session on disk has user-edited Title and assigned ReleaseMBID on track 1,
	// and placeholder metadata on track 2.
	sess := &UploadSession{
		ID:     "sessmerge01",
		Status: "ready",
		Tracks: []UploadTrackPreview{
			{RelPath: "01.flac", Title: "User Edited Title", Artist: "User Artist", ReleaseMBID: "11111111-1111-4111-8111-111111111111"},
			{RelPath: "02.flac", Title: "02", Artist: "Unknown Artist", Album: "Uploaded Album"},
		},
	}
	if err := fb.SaveUploadSession(context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	updates := map[string]UploadTrackPreview{
		"01.flac": {RelPath: "01.flac", Title: "AcoustID Title", Artist: "AcoustID Artist", RecordingMBID: "22222222-2222-4222-8222-222222222222", AcoustIDScore: 0.95},
		"02.flac": {RelPath: "02.flac", Title: "Real Title", Artist: "Real Artist", Album: "Real Album", RecordingMBID: "33333333-3333-4333-8333-333333333333", AcoustIDScore: 0.92},
	}
	merged := srv.applyFingerprintSessionUpdates(context.Background(), "sessmerge01", updates, sess)
	if merged.Tracks[0].Title != "User Edited Title" || merged.Tracks[0].RecordingMBID != "" {
		t.Fatalf("expected track 0 with assigned ReleaseMBID to be skipped, got %+v", merged.Tracks[0])
	}
	if merged.Tracks[1].Title != "Real Title" || merged.Tracks[1].Artist != "Real Artist" || merged.Tracks[1].Album != "Real Album" || merged.Tracks[1].RecordingMBID == "" {
		t.Fatalf("expected track 1 placeholders to be filled by AcoustID, got %+v", merged.Tracks[1])
	}
}
