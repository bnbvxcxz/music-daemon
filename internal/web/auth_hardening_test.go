// Package web tests covering Chunk D-G security, logging, link scoring, tar extraction, and folder browsing.
package web

import (
	"archive/tar"
	"context"
	"fmt"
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

func TestPBKDF2AndMultiUserSessionCookie(t *testing.T) {
	hash, err := app.HashPasswordPBKDF2("s3cr3t-pass")
	if err != nil {
		t.Fatalf("hashPasswordPBKDF2: %v", err)
	}
	if !strings.HasPrefix(hash, "pbkdf2_sha256$") {
		t.Fatalf("expected pbkdf2_sha256$ prefix, got %q", hash)
	}
	if !app.VerifyPasswordPBKDF2("s3cr3t-pass", hash) {
		t.Fatal("expected valid password to verify")
	}
	if app.VerifyPasswordPBKDF2("wrong-pass", hash) {
		t.Fatal("expected wrong password to fail")
	}

	auth := NewAuthManager(true)
	auth.Load(AuthRecord{
		Username:     "alice",
		PasswordHash: hash,
		SecretHex:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SetupDone:    true,
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", nil)
	if err := auth.IssueSessionCookieForUser(rec, req, "alice", "member"); err != nil {
		t.Fatalf("IssueSessionCookieForUser: %v", err)
	}

	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie to be set")
	}
	verifyReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	verifyReq.AddCookie(cookies[0])

	user, role, ok := auth.verifySessionCookie(verifyReq)
	if !ok || user != "alice" || role != "member" {
		t.Fatalf("verifySessionCookie = (%q, %q, %v), want (alice, member, true)", user, role, ok)
	}
	if got := auth.SessionUsername(verifyReq); got != "alice" {
		t.Fatalf("SessionUsername = %q, want alice", got)
	}
	if got := auth.SessionRole(verifyReq); got != "member" {
		t.Fatalf("SessionRole = %q, want member", got)
	}
}

func TestAdminRouteAndCSRFHardening(t *testing.T) {
	hash, err := app.HashPasswordPBKDF2("pass")
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuthManager(true)
	auth.Load(AuthRecord{
		Username:     "admin1",
		PasswordHash: hash,
		SecretHex:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SetupDone:    true,
	})
	fb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	srv, err := NewServer(fb, nil)
	if err == nil {
		srv.auth = auth
	}
	if err != nil {
		t.Fatal(err)
	}

	if !isAdminRoute("/settings") || !isAdminRoute("/settings/directories") || !isAdminRoute("/logs/clear") || !isAdminRoute("/audit/42/undo") {
		t.Fatal("expected admin routes to be detected")
	}
	if isAdminRoute("/library") {
		t.Fatal("expected /library not to be admin-only")
	}

	makeAuthedReq := func(method, target, user, role string) *http.Request {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
		_ = auth.IssueSessionCookieForUser(rec, r, user, role)
		r.AddCookie(rec.Result().Cookies()[0])
		return r
	}

	memberReq := makeAuthedReq(http.MethodGet, "/settings", "member1", "member")
	if srv.isAdminRequest(memberReq) {
		t.Fatal("expected member not to satisfy isAdminRequest")
	}
	adminReq := makeAuthedReq(http.MethodGet, "/settings", "admin1", "admin")
	if !srv.isAdminRequest(adminReq) {
		t.Fatal("expected admin to satisfy isAdminRequest")
	}

	// CSRF hardening: cross-site Sec-Fetch-Site and Origin: null must be rejected.
	handler := srv.Handler()
	for _, tc := range []struct {
		name   string
		header string
		val    string
	}{
		{"cross-site", "Sec-Fetch-Site", "cross-site"},
		{"origin-null", "Origin", "null"},
	} {
		req := makeAuthedReq(http.MethodPost, "/library/scan", "admin1", "admin")
		req.Host = "localhost:8080"
		req.Header.Set(tc.header, tc.val)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", tc.name, rr.Code)
		}
	}
}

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

	// 1. Root view
	var rootView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &rootView, LibraryQuery{Tab: "folders"}, tracks, trackAlbumKeys, albumMap)
	if len(rootView.Folders) != 2 {
		t.Fatalf("rootView.Folders = %d, want 2", len(rootView.Folders))
	}

	// 2. Inside /music -> child folder "Artist A"
	var musicView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &musicView, LibraryQuery{Tab: "folders", FolderPath: "/music"}, tracks, trackAlbumKeys, albumMap)
	if len(musicView.Folders) != 1 || musicView.Folders[0].Name != "Artist A" || musicView.Folders[0].AlbumCount != 1 {
		t.Fatalf("unexpected musicView.Folders: %+v", musicView.Folders)
	}
	if len(musicView.FolderBreadcrumbs) != 2 {
		t.Fatalf("unexpected breadcrumbs: %+v", musicView.FolderBreadcrumbs)
	}

	// 3. Inside /music/Artist A/Album X -> direct album
	var albumView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &albumView, LibraryQuery{Tab: "folders", FolderPath: "/music/Artist A/Album X"}, tracks, trackAlbumKeys, albumMap)
	if len(albumView.Folders) != 0 || len(albumView.Albums) != 1 || albumView.Albums[0].Title != "Album X" {
		t.Fatalf("unexpected albumView: folders=%+v albums=%+v", albumView.Folders, albumView.Albums)
	}

	// 4. Multi-disc collapse inside /vg-ost/Game OST
	var ostView LibraryView
	fb.PopulateLibraryFolders(context.Background(), &ostView, LibraryQuery{Tab: "folders", FolderPath: "/vg-ost/Game OST"}, tracks, trackAlbumKeys, albumMap)
	if len(ostView.Albums) != 1 || ostView.Albums[0].Title != "Game OST" {
		t.Fatalf("expected Disc 1 to collapse into /vg-ost/Game OST: %+v", ostView.Albums)
	}
}

func TestSecurityAuthSSRFAndPathGuardFixes(t *testing.T) {
	hash, err := app.HashPasswordPBKDF2("pass")
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuthManager(true)
	auth.Load(AuthRecord{
		Username:     "admin1",
		PasswordHash: hash,
		SecretHex:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SetupDone:    false,
	})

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
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = auth
	h := srv.Handler()

	// 1. /api/fs/browse and /static/* assets must work during /setup when auth is enabled.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+musicDir, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/fs/browse during setup = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	for _, asset := range []string{"/static/htmx.min.js", "/static/app.css", "/static/core.js", "/static/search.js", "/static/upload.js", "/static/player.js", "/static/modals_tags.js", "/static/modals_match.js", "/static/modals_context.js"} {
		aRec := httptest.NewRecorder()
		h.ServeHTTP(aRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, asset, nil))
		if aRec.Code != http.StatusOK {
			t.Fatalf("GET %s during setup = %d, want 200", asset, aRec.Code)
		}
	}

	// Complete setup; member must be blocked from admin mutation routes, including newly guarded routes.
	auth.Load(AuthRecord{
		Username:     "admin1",
		PasswordHash: hash,
		SecretHex:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SetupDone:    true,
	})
	for _, p := range []string{"/api/fs/browse", "/library/merge", "/library/tracks/split", "/quarantine/retry", "/releases/11111111-1111-4111-8111-111111111111/tags", "/tracks/1/tags", "/upload/session/s1/import"} {
		if !isAdminRoute(p) {
			t.Fatalf("expected %s to be admin-only", p)
		}
	}

	// 2. Session cookie handles '|' in username.
	cookieRec := httptest.NewRecorder()
	if err := auth.IssueSessionCookieForUser(cookieRec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", nil), "alice|bob", "member"); err != nil {
		t.Fatalf("IssueSessionCookieForUser with pipe: %v", err)
	}
	verifyReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	verifyReq.AddCookie(cookieRec.Result().Cookies()[0])
	if u, r, ok := auth.verifySessionCookie(verifyReq); !ok || u != "alice|bob" || r != "member" {
		t.Fatalf("verifySessionCookie(pipe) = (%q, %q, %v)", u, r, ok)
	}

	// 3. Untrusted X-Forwarded-Host must not satisfy matchesRequestHost; trusted proxy may.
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

	// 4. resolveScanRedirectTarget rejects /\ prefix.
	badRedir := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan?redirect=/%5Cevil.com", nil)
	badRedir.Form = map[string][]string{"redirect": {`/\evil.com`}}
	if got := resolveScanRedirectTarget(badRedir); got != "" {
		t.Fatalf("resolveScanRedirectTarget accepted unsafe redirect: %q", got)
	}

	// 5. handleTestWebhook blocks loopback URLs (SSRF).
	adminRec := httptest.NewRecorder()
	_ = auth.IssueSessionCookie(adminRec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", nil))
	adminCookie := adminRec.Result().Cookies()[0]
	hookReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/test-webhook", strings.NewReader("webhook_url=http://127.0.0.1:9999/hook"))
	hookReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hookReq.AddCookie(adminCookie)
	hookRec := httptest.NewRecorder()
	h.ServeHTTP(hookRec, hookReq)
	if hookRec.Code != http.StatusBadRequest {
		t.Fatalf("handleTestWebhook loopback status = %d, want 400", hookRec.Code)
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

func TestAuthPasswordMinLengthSessionCSRFAndTrustedProxy(t *testing.T) {
	auth := NewAuthManager(true)
	if _, err := auth.CompleteSetup("admin", "short77"); err == nil {
		t.Fatal("expected <8-char password to be rejected")
	}
	rec, err := auth.CompleteSetup("admin", "pass1234")
	if err != nil {
		t.Fatalf("CompleteSetup with 8-char password failed: %v", err)
	}
	if !strings.HasPrefix(rec.PasswordHash, "scrypt$") {
		t.Fatalf("expected scrypt$ hash prefix, got %q", rec.PasswordHash)
	}
	if !auth.VerifyCredentials("admin", "pass1234") {
		t.Fatal("VerifyCredentials failed for 8-char password")
	}
	// IPv6 addresses in the same /56 share a login rate-limit bucket.
	if got := loginRateLimitKey("2001:db8:1234:5600::1"); got != "2001:db8:1234:5600::/56" {
		t.Fatalf("loginRateLimitKey IPv6 = %q", got)
	}
	if got := loginRateLimitKey("2001:db8:1234:56ff::dead:beef"); got != "2001:db8:1234:5600::/56" {
		t.Fatalf("loginRateLimitKey IPv6 subnet = %q", got)
	}
	now := time.Now()
	for i := 0; i < 10; i++ {
		if !auth.AllowLoginAttempt(fmt.Sprintf("2001:db8:1234:5600::%x", i+1), now) {
			t.Fatalf("expected attempt %d in /56 to be allowed", i+1)
		}
	}
	if auth.AllowLoginAttempt("2001:db8:1234:56ff::99", now) {
		t.Fatal("expected 11th attempt in same IPv6 /56 to be rate-limited")
	}
	if !auth.AllowLoginAttempt("2001:db8:1234:5700::1", now) {
		t.Fatal("expected different IPv6 /56 to be allowed")
	}

	// Legacy PBKDF2 hash transparently rehashes to scrypt on VerifyCredentials.
	legacyHash, err := app.HashPasswordPBKDF2("legacy1234")
	if err != nil {
		t.Fatalf("HashPasswordPBKDF2: %v", err)
	}
	legacyAuth := NewAuthManager(true)
	legacyAuth.Load(AuthRecord{
		Username:     "bob",
		PasswordHash: legacyHash,
		SecretHex:    rec.SecretHex,
		SetupDone:    true,
	})
	if !legacyAuth.VerifyCredentials("bob", "legacy1234") {
		t.Fatal("expected legacy PBKDF2 password to verify")
	}
	if !strings.HasPrefix(legacyAuth.Record().PasswordHash, "scrypt$") {
		t.Fatalf("expected transparent rehash to scrypt$, got %q", legacyAuth.Record().PasswordHash)
	}

	// Single-artist album helper hides redundant track-row artist links only on single-artist releases.
	if !isSingleArtistAlbum("Midori", []TrackRow{{ArtistCredit: "Midori"}, {ArtistCredit: "Midori"}}) {
		t.Fatal("expected single-artist album to return true")
	}
	if isSingleArtistAlbum("Various Artists", []TrackRow{{ArtistCredit: "Artist A"}}) {
		t.Fatal("expected Various Artists album to return false")
	}
	if isSingleArtistAlbum("Midori", []TrackRow{{ArtistCredit: "Midori"}, {ArtistCredit: "Guest"}}) {
		t.Fatal("expected multi-artist tracklist to return false")
	}
	_ = rec

	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stageDir := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stageDir, 0o755)
	guard := tagger.NewPathGuard([]string{musicDir, stageDir}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stageDir})
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = auth
	srv.SetTrustedProxyHeader("Remote-User")
	srv.SetTrustedProxyCIDRs([]string{"10.0.0.0/8"})
	h := srv.Handler()

	// 1. Login via /login with 8-char password issues session cookie.
	loginReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader("username=admin&password=pass1234"))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther || len(loginRec.Result().Cookies()) == 0 {
		t.Fatalf("POST /login = %d cookies=%d, want 303 with session cookie", loginRec.Code, len(loginRec.Result().Cookies()))
	}
	sessCookie := loginRec.Result().Cookies()[0]

	// 2. Authenticated POST succeeds, while cross-site CSRF POST is blocked with 403.
	okPost := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	okPost.AddCookie(sessCookie)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okPost)
	if okRec.Code >= 400 {
		t.Fatalf("authenticated POST /queue/pause = %d, want <400", okRec.Code)
	}

	csrfPost := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	csrfPost.AddCookie(sessCookie)
	csrfPost.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfPost)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST /queue/pause = %d, want 403", csrfRec.Code)
	}

	// 3. Trusted proxy header attributes actor only from trusted CIDR, never untrusted IP.
	proxyReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	proxyReq.RemoteAddr = "10.1.2.3:5555"
	proxyReq.Header.Set("Remote-User", "lan-alice")
	if got := srv.resolveActor(proxyReq); got != "lan-alice" {
		t.Fatalf("resolveActor(trusted proxy) = %q, want lan-alice", got)
	}
	untrustedReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	untrustedReq.RemoteAddr = "203.0.113.5:5555"
	untrustedReq.Header.Set("Remote-User", "spoofed")
	if got := srv.resolveActor(untrustedReq); got == "spoofed" {
		t.Fatalf("resolveActor(untrusted) accepted spoofed header: %q", got)
	}
}
