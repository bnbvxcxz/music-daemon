// Package web tests covering security, logging, tar extraction, and folder browsing.
package web

import (
	"archive/tar"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestExtractTarSafeBoundsAndSymlinkSkip(t *testing.T) {
	tmp := t.TempDir()
	tarPath := filepath.Join(tmp, "test.tar")
	dstDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	tf, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(tf)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "evil-link",
		Typeflag: tar.TypeSymlink,
		Linkname: "/etc/passwd",
	}); err != nil {
		t.Fatal(err)
	}
	body := []byte("audio-data")
	if err := tw.WriteHeader(&tar.Header{
		Name: "album/01.flac",
		Mode: 0o644,
		Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tf.Close(); err != nil {
		t.Fatal(err)
	}

	if err := app.ExtractTarSafe(tarPath, dstDir, false); err != nil {
		t.Fatalf("ExtractTarSafe: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dstDir, "evil-link")); !os.IsNotExist(err) {
		t.Fatal("expected symlink entry to be skipped")
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "album", "01.flac"))
	if err != nil || string(got) != "audio-data" {
		t.Fatalf("extracted file mismatch: %q, err=%v", string(got), err)
	}
}

func TestLogBufferCircularWraparound(t *testing.T) {
	lb := NewLogBuffer(3)
	for _, msg := range []string{"one", "two", "three", "four", "five"} {
		_, _ = lb.Write([]byte("2026/12/11 10:00:00 " + msg + "\n"))
	}
	entries := lb.Entries("ALL", "", 10)
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
	}
	want := []string{"five", "four", "three"}
	for i, w := range want {
		if entries[i].Message != w {
			t.Fatalf("entries[%d].Message = %q, want %q", i, entries[i].Message, w)
		}
	}
}

func TestPopulateLibraryFolders(t *testing.T) {
	fb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	fb.SetDirectoryConfig(DirectoryConfig{
		MusicRoot:     "/music",
		ReadOnlyRoots: []string{"/vg-ost"},
	})

	tracks := []LibraryTrackRow{
		{
			TrackRow: TrackRow{
				ID:   1,
				Path: "/music/Artist A/Album X/01.flac",
			},
			AlbumTitle:  "Album X",
			AlbumArtist: "Artist A",
		},
		{
			TrackRow: TrackRow{
				ID:   2,
				Path: "/vg-ost/Game OST/Disc 1/01.flac",
			},
			AlbumTitle:  "Game OST",
			AlbumArtist: "Composer",
		},
	}
	trackAlbumKeys := []string{"alb1", "alb2"}
	albumMap := map[string]*LibraryAlbumRow{
		"alb1": {FirstTrackID: 1, Title: "Album X", AlbumArtist: "Artist A", CoverURL: "/covers/track/1"},
		"alb2": {FirstTrackID: 2, Title: "Game OST", AlbumArtist: "Composer", CoverURL: "/covers/track/2"},
	}

	var rootView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &rootView, LibraryQuery{Tab: "folders"}, tracks, trackAlbumKeys, albumMap)
	if len(rootView.Folders) != 2 {
		t.Fatalf("rootView.Folders = %d, want 2", len(rootView.Folders))
	}

	var musicView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &musicView, LibraryQuery{Tab: "folders", FolderPath: "/music"}, tracks, trackAlbumKeys, albumMap)
	if len(musicView.Folders) != 1 || musicView.Folders[0].Name != "Artist A" || musicView.Folders[0].AlbumCount != 1 {
		t.Fatalf("unexpected musicView.Folders: %+v", musicView.Folders)
	}
	if len(musicView.FolderBreadcrumbs) != 2 {
		t.Fatalf("unexpected breadcrumbs: %+v", musicView.FolderBreadcrumbs)
	}

	var albumView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &albumView, LibraryQuery{Tab: "folders", FolderPath: "/music/Artist A/Album X"}, tracks, trackAlbumKeys, albumMap)
	if len(albumView.Folders) != 0 || len(albumView.Albums) != 1 || albumView.Albums[0].Title != "Album X" {
		t.Fatalf("unexpected albumView: folders=%+v albums=%+v", albumView.Folders, albumView.Albums)
	}

	var ostView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &ostView, LibraryQuery{Tab: "folders", FolderPath: "/vg-ost/Game OST"}, tracks, trackAlbumKeys, albumMap)
	if len(ostView.Albums) != 1 || ostView.Albums[0].Title != "Game OST" {
		t.Fatalf("expected Disc 1 to collapse into /vg-ost/Game OST: %+v", ostView.Albums)
	}
}

func TestSecuritySSRFAndPathGuardFixes(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stageDir := filepath.Join(tmp, "staging")
	outsideDir := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stageDir, 0o755)
	_ = os.MkdirAll(outsideDir, 0o755)
	guard := tagger.NewPathGuard([]string{musicDir, stageDir}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stageDir})
	// 1. /api/fs/browse must NOT be exempted during /setup, while /static/* assets must work.
	setupSrv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	setupSrv.EnableSetupPrompt()
	rec := httptest.NewRecorder()
	setupSrv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+musicDir, nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /api/fs/browse during setup = %d (%s), want 303 redirect to /setup", rec.Code, rec.Body.String())
	}
	for _, asset := range []string{"/static/htmx.min.js", "/static/app.css", "/static/core.js", "/static/search.js", "/static/upload.js", "/static/player.js", "/static/modals_tags.js", "/static/modals_match.js", "/static/modals_context.js"} {
		aRec := httptest.NewRecorder()
		setupSrv.Handler().ServeHTTP(aRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, asset, nil))
		if aRec.Code != http.StatusOK {
			t.Fatalf("GET %s during setup = %d, want 200", asset, aRec.Code)
		}
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 2. Untrusted X-Forwarded-Host must not satisfy matchesRequestHost; trusted proxy may.
	untrusted := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan", nil)
	untrusted.Host = "internal:8080"
	untrusted.RemoteAddr = "198.51.100.10:4000"
	untrusted.Header.Set("X-Forwarded-Host", "evil.example")
	if srv.matchesRequestHost("evil.example", untrusted) {
		t.Fatal("expected untrusted X-Forwarded-Host to be rejected")
	}
	trusted := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan", nil)
	trusted.Host = "internal:8080"
	trusted.RemoteAddr = "127.0.0.1:4000"
	trusted.Header.Set("X-Forwarded-Host", "music.example")
	if !srv.matchesRequestHost("music.example", trusted) {
		t.Fatal("expected trusted proxy X-Forwarded-Host to be accepted")
	}

	// 3. resolveScanRedirectTarget rejects /\ prefix.
	badRedir := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan?redirect=/%5Cevil.com", nil)
	badRedir.Form = map[string][]string{"redirect": {`/\evil.com`}}
	if got := resolveScanRedirectTarget(badRedir); got != "" {
		t.Fatalf("resolveScanRedirectTarget accepted unsafe redirect: %q", got)
	}

	// 4. handleTestWebhook blocks loopback URLs (SSRF).
	hookReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/test-webhook", strings.NewReader("webhook_url=http://127.0.0.1:9999/hook"))
	hookReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hookRec := httptest.NewRecorder()
	h.ServeHTTP(hookRec, hookReq)
	if hookRec.Code != http.StatusBadRequest {
		t.Fatalf("handleTestWebhook loopback status = %d, want 400", hookRec.Code)
	}

	// 5. Cross-site Sec-Fetch-Site and Origin: null must be rejected (403).
	csrfReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site status = %d, want 403", csrfRec.Code)
	}
	nullReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	nullReq.Header.Set("Origin", "null")
	nullRec := httptest.NewRecorder()
	h.ServeHTTP(nullRec, nullReq)
	if nullRec.Code != http.StatusForbidden {
		t.Fatalf("Origin: null status = %d, want 403", nullRec.Code)
	}

	// 6. AssertInQuarantineDir rejects empty quarantine dir and quarantine dir itself.
	emptySB := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	if _, err := emptySB.AssertInQuarantineDir(t.Context(), filepath.Join(tmp, "x.flac")); err == nil {
		t.Fatal("expected AssertInQuarantineDir to fail when quarantineDir is empty")
	}
	qDir := filepath.Join(stageDir, "quarantine")
	_ = os.MkdirAll(qDir, 0o755)
	if _, err := sb.AssertInQuarantineDir(t.Context(), qDir); err == nil {
		t.Fatal("expected AssertInQuarantineDir to reject quarantine root itself")
	}

	// 7. handleBatchAlbums / handleBatchTracks return 409 when roots are missing.
	roSB := NewStoreBackend(context.Background(), nil, nil, nil, tagger.NewPathGuard(nil, nil))
	roSrv, err := NewServer(roSB, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/library/albums/batch", "action=organize&album_ids=1"},
		{"/library/tracks/batch", "action=organize&track_ids=1"},
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		roSrv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("POST %s without writable roots = %d, want 409", tc.path, w.Code)
		}
	}

	// 8. Templates must not use inline onclick/onsubmit for edit/inspect/import discard.
	for _, tmplName := range []string{"search.html", "health.html", "release_detail.html", "import.html"} {
		raw, rErr := os.ReadFile(filepath.Join("templates", tmplName))
		if rErr != nil {
			t.Fatalf("read %s: %v", tmplName, rErr)
		}
		s := string(raw)
		if strings.Contains(s, `onclick="openEditTrackModal(`) || strings.Contains(s, `onclick="openInspectModal(`) || strings.Contains(s, `onsubmit="return confirm('Discard upload session`) {
			t.Fatalf("%s still contains unsafe inline event handler", tmplName)
		}
	}
}
