package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
)

type batch3HealthBackend struct {
	*fakeWebBackend
	health LibraryHealthView
}

func (b *batch3HealthBackend) GetLibraryHealth(context.Context) (LibraryHealthView, error) {
	return b.health, nil
}

func (b *batch3HealthBackend) GetLibraryHealthTab(context.Context, string, int, int) (LibraryHealthView, error) {
	return b.health, nil
}

func TestSettingsIntegrationCardAlignmentAndPerServiceTest(t *testing.T) {
	fb := &fakeWebBackend{
		dlCfg: DownloaderConfig{
			Priority:       []string{"slskd", "ytdlp"},
			EnabledSources: map[string]bool{"slskd": true, "ytdlp": true, "subsonic": true, "acoustid": true},
			SubsonicURL:    "http://navidrome:4533",
		},
	}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=downloaders status = %d", rec.Code)
	}
	body := rec.Body.String()
	// Download Sources header keeps only Save Order & States; OpenSubsonic card hosts Trigger Navidrome Scan.
	if !strings.Contains(body, ">Save Order &amp; States<") {
		t.Fatalf("expected 'Save Order & States' button on Download Sources header")
	}
	if !strings.Contains(body, `/settings/test-connection?service=subsonic`) || !strings.Contains(body, `/settings/subsonic/scan`) {
		t.Fatalf("expected per-service Test and Trigger Navidrome Scan actions")
	}
	if !strings.Contains(body, `/settings/test-connection?service=acoustid`) || !strings.Contains(body, `/settings/test-connection?service=listenbrainz`) {
		t.Fatalf("expected per-service Test buttons on AcoustID and ListenBrainz cards")
	}

	// Filtered per-service test probe returns only the requested service badge.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/test-connection?service=subsonic", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /settings/test-connection?service=subsonic status = %d", rec2.Code)
	}
}

func TestMissingCoversHealthDistinguishesLocalVsCachedAndTrackCount(t *testing.T) {
	musicRoot := t.TempDir()
	stagingRoot := t.TempDir()
	alb1Dir := filepath.Join(musicRoot, "Artist1", "Album1")
	alb2Dir := filepath.Join(musicRoot, "Artist2", "Album2")
	_ = os.MkdirAll(alb1Dir, 0o755)
	_ = os.MkdirAll(alb2Dir, 0o755)
	cacheDir := filepath.Join(stagingRoot, ".cover-cache")
	_ = os.MkdirAll(cacheDir, 0o755)

	rel1 := "11111111-1111-4111-8111-111111111111"
	rg2 := "22222222-2222-4222-8222-222222222222"
	_ = os.WriteFile(filepath.Join(cacheDir, "cover-"+rel1+".jpg"), []byte("jpg"), 0o644)

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	if !sb.HasCachedRemoteCoverForIDs(context.Background(), rel1, "") {
		t.Fatal("expected rel1 disk-cached remote cover to be detected")
	}
	if sb.HasCachedRemoteCoverForIDs(context.Background(), "", rg2) {
		t.Fatal("expected rg2 without cached cover to report false")
	}

	hb := &batch3HealthBackend{
		fakeWebBackend: &fakeWebBackend{},
		health: LibraryHealthView{
			MissingCovers: []LibraryAlbumRow{
				{
					Title:          "Album With Cached Cover",
					AlbumArtist:    "Artist 1",
					ReleaseMBID:    rel1,
					DetailURL:      "/releases/mbz/" + rel1,
					TrackCount:     9,
					HasLocalCover:  false,
					HasCachedCover: true,
				},
				{
					Title:            "Album With No Cover",
					AlbumArtist:      "Artist 2",
					ReleaseGroupMBID: rg2,
					DetailURL:        "/release-groups/mbz/" + rg2,
					TrackCount:       5,
					HasLocalCover:    false,
					HasCachedCover:   false,
				},
			},
		},
	}
	srv, err := NewServer(hb, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_covers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health?tab=missing_covers status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "/releases/mbz/"+rel1) || !strings.Contains(body, "/release-groups/mbz/"+rg2) {
		t.Fatalf("expected MissingCovers links to use typed /releases/mbz/ and /release-groups/mbz/ routes")
	}
	if !strings.Contains(body, "Missing Local Cover") || !strings.Contains(body, "Cached Remote Cover ✓") || !strings.Contains(body, "Missing Remote / Cached Cover") {
		t.Fatalf("expected MissingCovers badges to distinguish local vs cached/remote cover")
	}
}

type lowDataTestBackend struct {
	*fakeWebBackend
	coverCfg coverart.Config
}

func (b *lowDataTestBackend) GetSettings(ctx context.Context) (SettingsView, error) {
	sv, err := b.fakeWebBackend.GetSettings(ctx)
	sv.CoverArt = b.coverCfg
	return sv, err
}

func (b *lowDataTestBackend) SaveCoverArtConfig(_ context.Context, cfg coverart.Config) error {
	b.coverCfg = cfg
	return nil
}

func TestLowDataModeBlocksCoversAndCandidates(t *testing.T) {
	sb := &lowDataTestBackend{
		fakeWebBackend: &fakeWebBackend{},
		coverCfg:       coverart.DefaultConfig(),
	}
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}

	saveReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/covers", strings.NewReader("low_data_mode=1&prov_caa=1"))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/covers = %d, want 303", saveRec.Code)
	}

	mbid := "11111111-1111-1111-1111-111111111111"
	for _, ep := range []string{
		"/covers/" + mbid,
		"/covers/track/1",
		"/covers/artist?mbid=" + mbid,
		"/covers/local-file?track_id=1&name=cover.jpg",
	} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, ep, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s in low-data mode = %d, want 404", ep, rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want no-store", ep, cc)
		}
	}

	candRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(candRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/candidates?mbid="+mbid, nil))
	if candRec.Code != http.StatusOK {
		t.Fatalf("GET /covers/candidates = %d", candRec.Code)
	}
	if strings.TrimSpace(candRec.Body.String()) != "[]" {
		t.Fatalf("expected empty candidates in low-data mode, got %q", candRec.Body.String())
	}

	pageRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pageRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=downloaders = %d", pageRec.Code)
	}
	if !strings.Contains(pageRec.Body.String(), `data-low-data="1"`) || !strings.Contains(pageRec.Body.String(), `name="low_data_mode"`) {
		t.Fatalf("expected low-data attribute and settings checkbox in HTML")
	}
}
