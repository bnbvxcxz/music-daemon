package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type countingCatalogStub struct {
	stubCatalogFetcher
	getReleaseCalls int
	searchCalls     int
	searchErr       error
}

func (c *countingCatalogStub) GetRelease(ctx context.Context, mbid string) (domain.Release, error) {
	c.getReleaseCalls++
	return c.stubCatalogFetcher.GetRelease(ctx, mbid)
}

func (c *countingCatalogStub) SearchReleases(_ context.Context, _ string, _ int) ([]domain.Release, error) {
	c.searchCalls++
	if c.searchErr != nil {
		return nil, c.searchErr
	}
	return nil, nil
}

func TestRuntimeBugFixesLocalCoversFastAndMatch503FailFast(t *testing.T) {
	tmp := t.TempDir()
	albumDir := filepath.Join(tmp, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(albumDir, "cover.jpg"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	b := NewStoreBackend(context.Background(), nil, nil, nil, tagger.NewPathGuard([]string{tmp}, nil))
	b.SetDirectoryConfig(DirectoryConfig{MusicRoot: tmp, StagingRoot: tmp})
	cat := &countingCatalogStub{
		searchErr: &httpclient.HTTPStatusError{StatusCode: http.StatusServiceUnavailable},
	}
	b.SetCatalogFetcher(cat)

	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// /covers/local-files must not invoke remote catalog lookup on cache miss.
	lfRec := httptest.NewRecorder()
	h.ServeHTTP(lfRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/local-files?mbid=11111111-1111-4111-8111-111111111111", nil))
	if lfRec.Code != http.StatusOK || cat.getReleaseCalls != 0 {
		t.Fatalf("/covers/local-files code=%d getReleaseCalls=%d", lfRec.Code, cat.getReleaseCalls)
	}

	// Interactive /match/search must fail fast on 503 without repeating relaxed fallback queries.
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=release&artist=Test&album=Album", nil))
	if mRec.Code != http.StatusServiceUnavailable || cat.searchCalls != 1 {
		t.Fatalf("/match/search 503 fail-fast: code=%d searchCalls=%d body=%s", mRec.Code, cat.searchCalls, mRec.Body.String())
	}
}

func TestLegacyRoutesRedirectArtistNavAndDebugToggle(t *testing.T) {
	defer domain.SetLogLevel("info")

	b := &fakeWebBackend{}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Legacy routes issue 301 redirects to /artists/mbz/{mbid} and /releases/mbz/{mbid}.
	artRedir := httptest.NewRecorder()
	h.ServeHTTP(artRedir, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/33333333-3333-4333-8333-333333333333?view=list", nil))
	if artRedir.Code != http.StatusMovedPermanently || artRedir.Header().Get("Location") != "/artists/mbz/33333333-3333-4333-8333-333333333333?view=list" {
		t.Fatalf("legacy artist redirect = %d loc=%q", artRedir.Code, artRedir.Header().Get("Location"))
	}

	relRedir := httptest.NewRecorder()
	h.ServeHTTP(relRedir, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/11111111-1111-4111-8111-111111111111", nil))
	if relRedir.Code != http.StatusMovedPermanently || relRedir.Header().Get("Location") != "/releases/mbz/11111111-1111-4111-8111-111111111111" {
		t.Fatalf("legacy release redirect = %d loc=%q", relRedir.Code, relRedir.Header().Get("Location"))
	}

	// Viewing an artist profile does not highlight Monitored Artists and omits Upload for Artist.
	artRec := httptest.NewRecorder()
	h.ServeHTTP(artRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/33333333-3333-4333-8333-333333333333", nil))
	if artRec.Code != http.StatusOK {
		t.Fatalf("GET /artists/mbz/{mbid} = %d", artRec.Code)
	}
	artBody := artRec.Body.String()
	if strings.Contains(artBody, `href="/artists" class="active"`) {
		t.Fatal("artist profile must not highlight Monitored Artists nav item")
	}
	if strings.Contains(artBody, "Upload for Artist") {
		t.Fatal("artist profile still contains removed Upload for Artist button")
	}

	// Flash toast uses compact .flash-toast instead of full-width .card, and /logs toggles debug logging.
	toastRec := httptest.NewRecorder()
	h.ServeHTTP(toastRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?msg=Saved", nil))
	if toastRec.Code != http.StatusOK || !strings.Contains(toastRec.Body.String(), `class="flash-toast"`) {
		t.Fatalf("expected .flash-toast pill for ?msg=Saved")
	}

	dbgReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/logs/debug", strings.NewReader("enabled=true"))
	dbgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dbgRec := httptest.NewRecorder()
	h.ServeHTTP(dbgRec, dbgReq)
	if dbgRec.Code != http.StatusSeeOther || !domain.IsDebugEnabled() {
		t.Fatalf("POST /logs/debug code=%d isDebug=%v", dbgRec.Code, domain.IsDebugEnabled())
	}
}

func TestUploadDoneProtectionTagPreservationAndClientIP(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stagingDir, 0o755)
	b := NewStoreBackend(context.Background(), nil, nil, nil, tagger.NewPathGuard([]string{musicDir, stagingDir}, nil))
	b.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	b.SetTagBackend(&regressionTagStub{tags: tagger.AudioTags{
		Title:       "Embedded Track",
		Artist:      "Real Artist",
		Album:       "Real Album",
		AlbumArtist: "Real Artist",
		ReleaseMBID: "11111111-1111-4111-8111-111111111111",
		TrackNumber: 2,
		DiscNumber:  1,
		Year:        2021,
	}})

	sessDir := filepath.Join(b.UploadRoot(context.Background()), "deadbeef01")
	if err := os.MkdirAll(filepath.Join(sessDir, "raw"), 0o755); err != nil {
		t.Fatal(err)
	}
	doneSess := &UploadSession{
		ID:          "deadbeef01",
		Status:      "done",
		Message:     "Imported 1 of 1 track(s)",
		ResultURL:   "/releases/mbz/11111111-1111-4111-8111-111111111111",
		ResultLabel: "Real Album",
		CreatedAt:   time.Now(),
	}
	if err := b.SaveUploadSession(context.Background(), doneSess); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// POST /upload/session/{id}/import or /extract on done session must keep status="done".
	for _, ep := range []string{"/upload/session/deadbeef01/import", "/upload/session/deadbeef01/extract"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, ep, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d: %s", ep, rec.Code, rec.Body.String())
		}
		var got UploadSession
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Status != "done" || got.ResultURL == "" {
			t.Fatalf("POST %s mutated done session: %+v err=%v", ep, got, err)
		}
	}

	// Verify upload_import trusts embedded file tags & MBID unless ReleaseMBIDExplicit=true.
	src := filepath.Join(sessDir, "raw", "02.flac")
	if err := os.WriteFile(src, []byte("fLaC\x00\x00\x00\x22"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr, _, errMsg := b.ImportSingleUploadTrackWithSession(
		context.Background(),
		"sess-test",
		"staging",
		UploadAlbumImportTarget{
			AlbumTitle:          "Uploaded Album",
			AlbumArtist:         "Unknown Artist",
			ReleaseMBID:         "22222222-2222-4222-8222-222222222222",
			ReleaseMBIDExplicit: false,
		},
		src,
		0, 1, false,
		"22222222-2222-4222-8222-222222222222",
		nil,
		filepath.Join(sessDir, "raw"), filepath.Join(sessDir, "extracted"), sessDir,
		nil,
		DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir},
		tagger.DefaultPathRulesConfig(),
		nil,
		UploadTrackPreview{RelPath: "02.flac", ReleaseMBID: "11111111-1111-4111-8111-111111111111"},
		1, 0, 1,
	)
	if errMsg != "" {
		t.Fatalf("ImportSingleUploadTrackWithSession failed: %s", errMsg)
	}
	if tr.AlbumTitle != "Real Album" || tr.AlbumArtist != "Real Artist" || tr.ReleaseMBID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("autofill overwrote embedded tags/MBID: got album=%q artist=%q mbid=%q", tr.AlbumTitle, tr.AlbumArtist, tr.ReleaseMBID)
	}

	// Trusted-proxy clientIP helper tests.
	srv.SetTrustedProxyCIDRs([]string{"10.0.0.0/8"})
	trustedReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	trustedReq.RemoteAddr = "10.1.2.3:4567"
	trustedReq.Header.Set("X-Forwarded-For", "203.0.113.9, 10.1.2.3")
	if got := srv.clientIP(trustedReq); got != "203.0.113.9" {
		t.Fatalf("trusted clientIP(XFF) = %q, want 203.0.113.9", got)
	}

	untrustedReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	untrustedReq.RemoteAddr = "198.51.100.77:5555"
	untrustedReq.Header.Set("X-Forwarded-For", "203.0.113.9")
	untrustedReq.Header.Set("X-Real-IP", "203.0.113.8")
	if got := srv.clientIP(untrustedReq); got != "198.51.100.77" {
		t.Fatalf("untrusted clientIP ignored headers = %q, want 198.51.100.77", got)
	}
}

type regressionTagStub struct{ tags tagger.AudioTags }

func (r *regressionTagStub) ReadTags(context.Context, string) (tagger.AudioTags, error) {
	return r.tags, nil
}

func (r *regressionTagStub) WriteTags(context.Context, string, tagger.TagPatch) error {
	return nil
}

func TestWebSecurityHardeningRound2(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetTrustedProxyCIDRs([]string{"10.0.0.0/8"})

	// 1. Origin scheme mismatch rejected.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://music.local/settings", nil)
	req.Host = "music.local"
	req.Header.Set("Origin", "https://music.local")
	if reason := srv.rejectUnsafeCrossOrigin(req); reason == "" {
		t.Fatal("expected Origin scheme mismatch to be rejected")
	}

	// Trusted X-Forwarded-Proto=https matches https Origin.
	reqHTTPS := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://music.local/settings", nil)
	reqHTTPS.Host = "music.local"
	reqHTTPS.RemoteAddr = "10.1.2.3:4567"
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	reqHTTPS.Header.Set("Origin", "https://music.local")
	if reason := srv.rejectUnsafeCrossOrigin(reqHTTPS); reason != "" {
		t.Fatalf("expected trusted X-Forwarded-Proto=https to match https Origin, got %q", reason)
	}

	// 2. CSP includes required baseline directives.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("CSP missing default-src 'self': %q", csp)
	}

	// 3. rateBuckets is hard-capped at 4096 under spoofed IPs.
	for i := 0; i < 4200; i++ {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan", nil)
		r.RemoteAddr = fmt.Sprintf("198.51.%d.%d:1234", (i/250)+1, (i%250)+1)
		srv.allowExpensiveRoute(r, "/library/scan")
	}
	srv.rateMu.Lock()
	bucketCount := len(srv.rateBuckets)
	srv.rateMu.Unlock()
	if bucketCount > 4096 {
		t.Fatalf("rateBuckets exceeded cap: %d", bucketCount)
	}

	// 4. isPrivateOrLocalHost fails closed on DNS lookup failure.
	if !isPrivateOrLocalHost(context.Background(), "nonexistent.invalid.localtest") {
		t.Fatal("expected isPrivateOrLocalHost to fail closed on DNS failure")
	}

	// 5. handleImportBackup enforces 20 MiB MaxBytesReader on multipart uploads.
	oversized := strings.NewReader(strings.Repeat("a", (20<<20)+1024))
	impReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore", oversized)
	impReq.Header.Set("Content-Type", "multipart/form-data; boundary=abc")
	impRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusBadRequest {
		t.Fatalf("oversized multipart restore status = %d, want 400", impRec.Code)
	}
}
