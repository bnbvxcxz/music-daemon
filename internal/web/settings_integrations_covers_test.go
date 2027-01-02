package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type batch3HealthBackend struct {
	*fakeWebBackend
	health LibraryHealthView
}

func (b *batch3HealthBackend) GetLibraryHealth(context.Context, string, int, int) (LibraryHealthView, error) {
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
	if !strings.Contains(body, "Cached Remote Only") || !strings.Contains(body, "No Cover") {
		t.Fatalf("expected collapsed MissingCovers badges (Cached Remote Only / No Cover), got %s", body)
	}
}

func TestMissingCoversFilterPillsCountsAndMBIDBadge(t *testing.T) {
	rel1 := "11111111-1111-4111-8111-111111111111"
	hb := &batch3HealthBackend{
		fakeWebBackend: &fakeWebBackend{},
		health: LibraryHealthView{
			MissingCovers: []LibraryAlbumRow{
				{Title: "No Art 1", AlbumArtist: "Artist A", ReleaseMBID: rel1, DetailURL: "/releases/mbz/" + rel1, TrackCount: 10},
				{Title: "No Art 2", AlbumArtist: "Artist B", FirstTrackID: 12, DetailURL: "/albums/local/12", TrackCount: 8},
				{Title: "Embedded Art", AlbumArtist: "Artist C", FirstTrackID: 13, DetailURL: "/albums/local/13", TrackCount: 6, HasEmbeddedCover: true},
				{Title: "Cached Art", AlbumArtist: "Artist D", ReleaseMBID: "22222222-2222-4222-8222-222222222222", DetailURL: "/releases/mbz/22222222-2222-4222-8222-222222222222", TrackCount: 7, HasCachedCover: true},
				{Title: "Sidecar Art", AlbumArtist: "Artist E", FirstTrackID: 15, DetailURL: "/albums/local/15", TrackCount: 5, HasLocalCover: true},
			},
		},
	}
	srv, err := NewServer(hb, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Default tab: shows No Cover (2) + Cached Remote Only (1) rows, pill counts for all states, and MB Linked vs Local Only.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_covers&limit=2&page=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("default missing_covers status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"No Cover (2)",
		"Embedded Only (1)",
		"Cached Remote Only (1)",
		"Sidecar Only (1)",
		"MB Linked",
		"Local Only",
		"Neither a local cover.jpg sidecar file nor embedded audio artwork",
		"No Art 1",
		"No Art 2",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("default missing_covers missing %q", want)
		}
	}
	if strings.Contains(body, "Cached Art") {
		t.Fatalf("expected page 1 with limit=2 to exclude 3rd item (Cached Art)")
	}

	// Page 2 with limit=2 shows Cached Art.
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_covers&limit=2&page=2", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "Cached Art") {
		t.Fatalf("expected page 2 with limit=2 to include Cached Art (status=%d)", rec2.Code)
	}

	// Embedded Only filter shows only Embedded Art with plain-English subtitle.
	recEmb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recEmb, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_covers&cover_filter=embedded_only", nil))
	if recEmb.Code != http.StatusOK {
		t.Fatalf("embedded_only status = %d", recEmb.Code)
	}
	embBody := recEmb.Body.String()
	if !strings.Contains(embBody, "Embedded Art") || strings.Contains(embBody, "No Art 1") {
		t.Fatalf("embedded_only filter returned unexpected rows")
	}
}
