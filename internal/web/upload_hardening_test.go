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

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestCSRFPutRejectedCrossOrigin(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "http://localhost:8095/upload/session/abc123/chunk?relpath=01.flac&offset=0&total=4", bytes.NewReader([]byte("test")))
	req.Host = "localhost:8095"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PUT status = %d, want 403", rec.Code)
	}
}

func TestUploadSessionIDValidationRejectsTraversal(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, badID := range []string{"foo..bar", "bad.id", "a$b"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/upload/session/"+badID, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET /upload/session/%s status = %d, want 400", badID, rec.Code)
		}
	}
}

func TestMergeUploadByteRangePreventsSparseDone(t *testing.T) {
	// Receiving [5, 10) of a 10-byte file must NOT mark Done=true.
	ranges, cov := MergeUploadByteRange(nil, 5, 10)
	if cov != 5 || len(ranges) != 1 || (ranges[0].Start == 0 && ranges[0].End >= 10) {
		t.Fatalf("unexpected ranges after tail chunk: %+v cov=%d", ranges, cov)
	}
	// Receiving [0, 5) completes contiguous [0, 10).
	ranges, cov = MergeUploadByteRange(ranges, 0, 5)
	if cov != 10 || len(ranges) != 1 || ranges[0].Start != 0 || ranges[0].End != 10 {
		t.Fatalf("expected contiguous [0, 10) after head chunk, got %+v cov=%d", ranges, cov)
	}
}

func TestRunUploadImportCleansUpRawAndExtractedDirs(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{musicRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	sessID := "sess-cleanup-test"
	sessDir := filepath.Join(sb.UploadRoot(context.Background()), sessID)
	rawFile := filepath.Join(sessDir, "raw", "bad.flac")
	if err := os.MkdirAll(filepath.Dir(rawFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rawFile, []byte("not-real-flac"), 0o644); err != nil {
		t.Fatal(err)
	}

	sess := &UploadSession{
		ID:     sessID,
		Status: "importing",
	}
	if err := sb.SaveUploadSession(context.Background(), sess); err != nil {
		t.Fatal(err)
	}

	sb.RunUploadImport(sessID, UploadImportRequest{Mode: "library"})
	if _, err := os.Stat(filepath.Join(sessDir, "raw")); !os.IsNotExist(err) {
		t.Fatalf("expected raw dir to be removed after runUploadImport, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(sessDir, "session.json")); err != nil {
		t.Fatalf("expected session.json preserved for status polling: %v", err)
	}
}

func TestRunUploadImportPartialAlbumsPreservesRemainingAndMarksReady(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	for _, d := range []string{musicRoot, stagingRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	sessID := "deadbeef01"
	sessDir := filepath.Join(sb.UploadRoot(context.Background()), sessID)
	fileA := filepath.Join(sessDir, "raw", "albumA", "01.flac")
	fileB := filepath.Join(sessDir, "raw", "albumB", "01.flac")
	for _, f := range []string{fileA, fileB} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("flac-bytes"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	sess := &UploadSession{
		ID:          sessID,
		Status:      "importing",
		TotalTracks: 2,
		Tracks: []UploadTrackPreview{
			{RelPath: "albumA/01.flac", Album: "Album A", AlbumArtist: "Artist A", Track: 1, Disc: 1},
			{RelPath: "albumB/01.flac", Album: "Album B", AlbumArtist: "Artist B", Track: 1, Disc: 1},
		},
		AlbumGroups: []UploadAlbumGroup{
			{Key: "kA", AlbumTitle: "Album A", AlbumArtist: "Artist A", Tracks: []UploadTrackPreview{{RelPath: "albumA/01.flac", Album: "Album A", AlbumArtist: "Artist A", Track: 1, Disc: 1}}},
			{Key: "kB", AlbumTitle: "Album B", AlbumArtist: "Artist B", Tracks: []UploadTrackPreview{{RelPath: "albumB/01.flac", Album: "Album B", AlbumArtist: "Artist B", Track: 1, Disc: 1}}},
		},
	}
	if err := sb.SaveUploadSession(context.Background(), sess); err != nil {
		t.Fatal(err)
	}

	sb.RunUploadImport(sessID, UploadImportRequest{
		Mode: "staging",
		Albums: []UploadAlbumImportTarget{{
			Key:         "kA",
			AlbumTitle:  "Album A",
			AlbumArtist: "Artist A",
			RelPaths:    []string{"albumA/01.flac"},
		}},
	})

	if _, err := os.Stat(fileB); err != nil {
		t.Fatalf("expected unimported album B file %s preserved: %v", fileB, err)
	}
	if _, err := os.Stat(fileA); !os.IsNotExist(err) {
		t.Fatalf("expected targeted album A source file %s removed/moved", fileA)
	}
	after, err := sb.LoadUploadSession(context.Background(), sessID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "ready" {
		t.Fatalf("expected session status ready for remaining album, got %q (err=%q)", after.Status, after.Error)
	}
	if len(after.AlbumGroups) != 1 || after.AlbumGroups[0].AlbumTitle != "Album B" {
		t.Fatalf("expected only Album B remaining in AlbumGroups, got %+v", after.AlbumGroups)
	}
}

func TestHandleUploadChunkValidationAndFingerprintRebuild(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	for _, d := range []string{musicRoot, stagingRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	sessID := "deadbeef02"
	sessDir := filepath.Join(sb.UploadRoot(context.Background()), sessID)
	if err := os.MkdirAll(filepath.Join(sessDir, "raw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sb.SaveUploadSession(context.Background(), &UploadSession{
		ID:     sessID,
		Status: "uploading",
		Files:  []UploadFileEntry{{RelPath: "01.flac", Size: 0}},
		Tracks: []UploadTrackPreview{{RelPath: "01.flac", Album: "Uploaded Album", AlbumArtist: "Unknown Artist"}},
	}); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Invalid offset -> 400.
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "http://localhost:8095/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=bad&total=4", strings.NewReader("ab"))
	req.Host = "localhost:8095"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad offset status = %d, want 400", rec.Code)
	}

	// Negative total -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "http://localhost:8095/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=0&total=-1", strings.NewReader("ab"))
	req.Host = "localhost:8095"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("negative total status = %d, want 400", rec.Code)
	}

	// Oversized Content-Length (>32 MiB) -> 413.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "http://localhost:8095/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=0&total=4", strings.NewReader("ab"))
	req.Host = "localhost:8095"
	req.ContentLength = (33 << 20)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunk status = %d, want 413", rec.Code)
	}

	// Valid chunk updates sess.TotalBytes when initially 0.
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "http://localhost:8095/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=0&total=10", strings.NewReader("hello"))
	req.Host = "localhost:8095"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid chunk status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var chunkResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &chunkResp); err != nil {
		t.Fatal(err)
	}
	sessAfter, err := sb.LoadUploadSession(context.Background(), sessID)
	if err != nil {
		t.Fatal(err)
	}
	if sessAfter.TotalBytes != 10 {
		t.Fatalf("expected sess.TotalBytes=10, got %d", sessAfter.TotalBytes)
	}

	// applyFingerprintSessionUpdates rebuilds AlbumGroups.
	updated := UploadTrackPreview{
		RelPath:     "01.flac",
		Title:       "Identified Song",
		Artist:      "Real Artist",
		AlbumArtist: "Real Artist",
		Album:       "Real Album",
	}
	res := srv.applyFingerprintSessionUpdates(context.Background(), sessID, map[string]UploadTrackPreview{"01.flac": updated}, sessAfter)
	if len(res.AlbumGroups) != 1 || res.AlbumGroups[0].AlbumTitle != "Real Album" {
		t.Fatalf("expected AlbumGroups rebuilt to Real Album, got %+v", res.AlbumGroups)
	}
}

type uploadMBIDTestTagger struct {
	readTags  tagger.AudioTags
	lastPatch tagger.TagPatch
}

func (u *uploadMBIDTestTagger) ReadTags(context.Context, string) (tagger.AudioTags, error) {
	return u.readTags, nil
}

func (u *uploadMBIDTestTagger) WriteTags(_ context.Context, _ string, p tagger.TagPatch) error {
	u.lastPatch = p
	return nil
}

func (u *uploadMBIDTestTagger) ExtractCover(context.Context, string) ([]byte, error) {
	return nil, nil
}

func (u *uploadMBIDTestTagger) EmbedCover(context.Context, string, []byte) error { return nil }

func TestUploadPreservesEmbeddedMBIDTags(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(stagingDir, "01.flac")
	if err := os.WriteFile(audioPath, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}

	relMBID := "11111111-1111-4111-8111-111111111111"
	rgMBID := "22222222-2222-4222-8222-222222222222"
	recMBID := "33333333-3333-4333-8333-333333333333"
	rtMBID := "44444444-4444-4444-8444-444444444444"
	artMBID := "55555555-5555-4555-8555-555555555555"

	tb := &uploadMBIDTestTagger{
		readTags: tagger.AudioTags{
			Title:            "Kite",
			Artist:           "Advantage Lucy",
			Album:            "Oarfish",
			AlbumArtist:      "Advantage Lucy",
			TrackNumber:      1,
			DiscNumber:       1,
			ReleaseMBID:      relMBID,
			ReleaseGroupMBID: rgMBID,
			RecordingMBID:    recMBID,
			ReleaseTrackMBID: rtMBID,
			ArtistMBIDs:      []string{artMBID},
			AlbumArtistMBIDs: []string{artMBID},
		},
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetTagBackend(tb)

	preview := sb.InspectUploadedAudio(context.Background(), audioPath, "", "01.flac")
	if preview.ReleaseMBID != relMBID || preview.ReleaseGroupMBID != rgMBID || preview.RecordingMBID != recMBID || preview.ReleaseTrackMBID != rtMBID {
		t.Fatalf("InspectUploadedAudio lost MBIDs: %+v", preview)
	}
	if len(preview.ArtistMBIDs) != 1 || preview.ArtistMBIDs[0] != artMBID {
		t.Fatalf("InspectUploadedAudio lost ArtistMBIDs: %+v", preview.ArtistMBIDs)
	}
	groups := GroupUploadTracksByAlbum([]UploadTrackPreview{preview})
	if len(groups) != 1 || groups[0].ReleaseMBID != relMBID {
		t.Fatalf("GroupUploadTracksByAlbum ReleaseMBID = %+v, want %s", groups, relMBID)
	}

	outPath := filepath.Join(musicDir, "01.flac")
	if err := os.WriteFile(outPath, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sb.WriteUploadTrackTagsWithMBIDs(context.Background(), outPath, preview, preview.Album, preview.AlbumArtist, 1, 1, 1999, nil); err != nil {
		t.Fatalf("WriteUploadTrackTagsWithMBIDs err: %v", err)
	}
	if tb.lastPatch.ReleaseMBID == nil || *tb.lastPatch.ReleaseMBID != relMBID {
		t.Fatalf("WriteTags ReleaseMBID = %v, want %s", tb.lastPatch.ReleaseMBID, relMBID)
	}
	if tb.lastPatch.RecordingMBID == nil || *tb.lastPatch.RecordingMBID != recMBID {
		t.Fatalf("WriteTags RecordingMBID = %v, want %s", tb.lastPatch.RecordingMBID, recMBID)
	}
	if tb.lastPatch.ReleaseGroupMBID == nil || *tb.lastPatch.ReleaseGroupMBID != rgMBID {
		t.Fatalf("WriteTags ReleaseGroupMBID = %v, want %s", tb.lastPatch.ReleaseGroupMBID, rgMBID)
	}
	if tb.lastPatch.ReleaseTrackMBID == nil || *tb.lastPatch.ReleaseTrackMBID != rtMBID {
		t.Fatalf("WriteTags ReleaseTrackMBID = %v, want %s", tb.lastPatch.ReleaseTrackMBID, rtMBID)
	}
	if tb.lastPatch.ArtistMBIDs == nil || len(*tb.lastPatch.ArtistMBIDs) != 1 || (*tb.lastPatch.ArtistMBIDs)[0] != artMBID {
		t.Fatalf("WriteTags ArtistMBIDs = %v, want [%s]", tb.lastPatch.ArtistMBIDs, artMBID)
	}
	if tb.lastPatch.AlbumArtistMBIDs == nil || len(*tb.lastPatch.AlbumArtistMBIDs) != 1 || (*tb.lastPatch.AlbumArtistMBIDs)[0] != artMBID {
		t.Fatalf("WriteTags AlbumArtistMBIDs = %v, want [%s]", tb.lastPatch.AlbumArtistMBIDs, artMBID)
	}
}

func TestStoreBackendShutdownWaitsForTrackedUpload(t *testing.T) {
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
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	sb.StartUploadExtract("missing-session-extract")
	sb.StartUploadImport("missing-session-import", UploadImportRequest{Mode: "library"})

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sb.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown returned error: %v", err)
	}
}

func TestUploadChunkRejectsMissingSessionWrongStatusUndeclaredRelAndBadOffset(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	for _, d := range []string{musicRoot, stagingRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Non-existent session must 404 without creating directories.
	missingID := "deadbeef99"
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+missingID+"/chunk?relpath=01.flac&offset=0&total=4", strings.NewReader("test"))
	req.Host = "localhost:8095"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
	}
	if _, statErr := os.Stat(filepath.Join(sb.UploadRoot(context.Background()), missingID)); !os.IsNotExist(statErr) {
		t.Fatalf("expected no session dir created for missing session, got statErr=%v", statErr)
	}

	// 2. Valid session with declared file.
	sessID := "deadbeef88"
	if err := sb.SaveUploadSession(context.Background(), &UploadSession{
		ID:     sessID,
		Status: "uploading",
		Files:  []UploadFileEntry{{RelPath: "01.flac", Size: 4}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2a. Undeclared relpath must 400.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sessID+"/chunk?relpath=other.flac&offset=0&total=4", strings.NewReader("test"))
	req.Host = "localhost:8095"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("undeclared relpath status = %d, want 400", rec.Code)
	}

	// 2b. Offset beyond file size must 400.
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=10&total=10", strings.NewReader("test"))
	req.Host = "localhost:8095"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized offset status = %d, want 400", rec.Code)
	}

	// 3. Non-uploading status must 409.
	if err := sb.SaveUploadSession(context.Background(), &UploadSession{
		ID:     sessID,
		Status: "done",
		Files:  []UploadFileEntry{{RelPath: "01.flac", Size: 4}},
	}); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sessID+"/chunk?relpath=01.flac&offset=0&total=4", strings.NewReader("test"))
	req.Host = "localhost:8095"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("non-uploading status = %d, want 409", rec.Code)
	}
}

func TestUploadReadySessionAcceptsAddedTrackAndProgressUI(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	for _, d := range []string{musicRoot, stagingRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	sessID := "deadbeef77"
	if err := sb.SaveUploadSession(context.Background(), &UploadSession{
		ID:     sessID,
		Status: "ready",
		Files:  []UploadFileEntry{{RelPath: "01.flac", Size: 4}},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sessID+"/chunk?relpath=02.flac&offset=0&total=4", strings.NewReader("test"))
	req.Host = "localhost:8095"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ready session add-track chunk = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/upload.js", nil))
	upJS := upRec.Body.String()
	if !strings.Contains(upJS, `status === "extracting"`) || !strings.Contains(upJS, `parsed.status === "ready"`) {
		t.Fatalf("upload.js missing extracting/importing progress or ready/paused poll stop")
	}

	impRec := httptest.NewRecorder()
	h.ServeHTTP(impRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil))
	impBody := impRec.Body.String()
	if !strings.Contains(impBody, `cr.status === 429 || cr.status >= 500`) || !strings.Contains(impBody, `if (!dz.contains(e.relatedTarget))`) {
		t.Fatalf("/import missing fail-fast chunk error handling or dragleave guard")
	}
}
