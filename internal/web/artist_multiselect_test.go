package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestArtistMultiSelectBarAndAttributesAndBulkAcquire(t *testing.T) {
	const (
		artistMBID = "88888888-8888-4888-8888-888888888888"
		rgOwned    = "11111111-1111-4111-8111-111111111111"
		rgMissing  = "22222222-2222-4222-8222-222222222222"
		relOwned   = "aaaa1111-1111-4111-8111-111111111111"
	)
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	b := &canonicalArtistTestBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		artistDetail: ArtistDetailView{
			Artist: ArtistRow{MBID: artistMBID, Name: "Bladee", Monitored: true},
			Status: "ready",
			LocalAlbums: []app.LibraryAlbumRow{
				{Title: "Eversince", ReleaseMBID: relOwned, ReleaseGroupMBID: rgOwned, FirstTrackID: 10, DetailURL: "/albums/local/10", TrackCount: 12},
			},
			LocalAlbumsMain: []app.LibraryAlbumRow{
				{Title: "Eversince", ReleaseMBID: relOwned, ReleaseGroupMBID: rgOwned, FirstTrackID: 10, DetailURL: "/albums/local/10", TrackCount: 12},
			},
			Albums: []app.DiscographyCard{
				{
					ReleaseGroup:    domain.ReleaseGroup{MBID: rgOwned, Title: "Eversince", ArtistCredit: "Bladee", PrimaryType: "Album"},
					ReleaseMBID:     relOwned,
					FirstTrackID:    10,
					LocalTrackCount: 12,
					StatusLabel:     "Owned",
				},
				{
					ReleaseGroup: domain.ReleaseGroup{MBID: rgMissing, Title: "Red Light", ArtistCredit: "Bladee", PrimaryType: "Album"},
					StatusLabel:  "Not Downloaded",
				},
			},
			TrackCount: 12,
		},
	}
	srv, err := NewServer(b, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Library tab: selectable cards with stable data-select-key, data-owned="1", Select All button, and acquire action.
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artistMBID+"?tab=library", nil))
	if recLib.Code != http.StatusOK {
		t.Fatalf("GET library tab = %d", recLib.Code)
	}
	libBody := recLib.Body.String()
	for _, want := range []string{
		`data-ui-action="select-visible-albums"`,
		`data-ui-action="select-all-albums"`,
		`id="album-bulk-acquire-btn"`,
		`data-select-key="` + rgOwned + `"`,
		`data-owned="1"`,
		`class="select-pill"`,
	} {
		if !strings.Contains(libBody, want) {
			t.Errorf("library tab missing %q", want)
		}
	}

	// Discography tab: both owned and unowned cards are selectable with accurate data-owned / data-missing attributes.
	recDisc := httptest.NewRecorder()
	h.ServeHTTP(recDisc, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artistMBID+"?tab=discography", nil))
	if recDisc.Code != http.StatusOK {
		t.Fatalf("GET discography tab = %d", recDisc.Code)
	}
	discBody := recDisc.Body.String()
	for _, want := range []string{
		`data-select-key="` + rgOwned + `" data-owned="1" data-missing="0"`,
		`data-select-key="` + rgMissing + `" data-owned="0" data-missing="1"`,
		`class="select-pill"`,
	} {
		if !strings.Contains(discBody, want) {
			t.Errorf("discography tab missing %q", want)
		}
	}

	// Static JS & CSS wiring checks.
	jsBytes, err := os.ReadFile(filepath.Join("static", "modals_context.js"))
	if err != nil {
		t.Fatalf("read modals_context.js: %v", err)
	}
	js := string(jsBytes)
	for _, want := range []string{
		`__mdSelectedAlbums`,
		`Add to Library / Grab (`,
		`Auto Reacquire (`,
		`window.selectAllAlbums =`,
		`window.selectVisibleAlbums =`,
		`htmx:afterSettle`,
		`isContentEditable`,
		`["INPUT", "TEXTAREA", "SELECT"]`,
		`/wanted/albums/bulk`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("modals_context.js missing %q", want)
		}
	}

	cssBytes, err := os.ReadFile(filepath.Join("static", "app.css"))
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssBytes)
	if !strings.Contains(css, `outline: 2px solid var(--accent); outline-offset: -2px;`) {
		t.Errorf("app.css missing non-layout-shifting outline highlight for .album-card.selected")
	}

	// POST /wanted/albums/bulk accepts grab_missing and reacquire.
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"grab_missing", "Queued 1 album(s) for download"},
		{"reacquire", "Queued 1 album(s) for reacquisition"},
	} {
		form := "mode=" + tc.mode + "&redirect=/artists/mbz/" + artistMBID + "&items=%5B%7B%22kind%22%3A%22release_group%22%2C%22mbid%22%3A%22" + rgMissing + "%22%2C%22artist_name%22%3A%22Bladee%22%2C%22title%22%3A%22Red+Light%22%7D%5D"
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/wanted/albums/bulk", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /wanted/albums/bulk mode=%s status=%d body=%s", tc.mode, rec.Code, rec.Body.String())
		}
		loc := rec.Header().Get("Location")
		if !strings.Contains(loc, "msg=") {
			t.Fatalf("POST /wanted/albums/bulk mode=%s missing flash msg in Location=%q", tc.mode, loc)
		}
	}
}
