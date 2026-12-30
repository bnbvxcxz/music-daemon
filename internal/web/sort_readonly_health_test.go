package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type healthViewBackend struct {
	*fakeWebBackend
	hv LibraryHealthView
}

func (b *healthViewBackend) GetLibraryHealth(context.Context, string, int, int) (LibraryHealthView, error) {
	return b.hv, nil
}

func TestTabAwareDefaultSortAndStatsAlias(t *testing.T) {
	artQ := app.NormalizeSortQuery(app.LibraryQuery{Tab: "artists"})
	if artQ.Sort != "alb_artist" || artQ.Dir != "asc" {
		t.Fatalf("artists default sort = (%q, %q), want (alb_artist, asc)", artQ.Sort, artQ.Dir)
	}
	trkQ := app.NormalizeSortQuery(app.LibraryQuery{Tab: "tracks"})
	if trkQ.Sort != "last_added" || trkQ.Dir != "desc" {
		t.Fatalf("tracks default sort = (%q, %q), want (last_added, desc)", trkQ.Sort, trkQ.Dir)
	}

	guard := tagger.NewPathGuard([]string{t.TempDir(), t.TempDir()}, nil)
	be := &healthViewBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		hv: LibraryHealthView{
			MissingMBIDs:      []app.LibraryTrackRow{{ID: 1, Title: "T", ArtistCredit: "A", AlbumTitle: "Al"}},
			MissingMBIDsTotal: 1,
		},
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stats?view=below_cutoff", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/library?tab=tracks&smart=below_cutoff" {
		t.Fatalf("GET /stats?view=below_cutoff status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	recH := httptest.NewRecorder()
	h.ServeHTTP(recH, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_mbids", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health?tab=missing_mbids status = %d", recH.Code)
	}
	body := recH.Body.String()
	if strings.Contains(body, `action="/tracks/`) && strings.Contains(body, `>Ignore MB<`) {
		t.Fatalf("/maintenance/health?tab=missing_mbids should not render per-row <form> for Ignore MB")
	}
	if !strings.Contains(body, `action="/maintenance/auto-match"`) || !strings.Contains(body, `Run Auto-Match`) {
		t.Fatalf("/maintenance/health?tab=missing_mbids missing Run Auto-Match trigger")
	}

	reqM := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/maintenance/auto-match", strings.NewReader("redirect=%2Fmaintenance%2Fhealth%3Ftab%3Dmissing_mbids"))
	reqM.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recM := httptest.NewRecorder()
	h.ServeHTTP(recM, reqM)
	if recM.Code != http.StatusSeeOther || !strings.Contains(recM.Header().Get("Location"), "Queued+background+MBID+auto-match+job") {
		t.Fatalf("POST /maintenance/auto-match = (%d, %q)", recM.Code, recM.Header().Get("Location"))
	}
}

func TestReadOnlyRootsAllowScan(t *testing.T) {
	roDir := t.TempDir()
	be := roWebBackend{&fakeWebBackend{}}
	guard := tagger.NewPathGuard(nil, []string{roDir})
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/scan", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /library/scan with READ_ONLY_ROOTS status = %d, want 303 (%s)", rec.Code, rec.Body.String())
	}
}

func TestHealthRowBounds(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir(), t.TempDir()}, nil)
	var hv LibraryHealthView
	for i := 0; i < 600; i++ {
		hv.MissingMBIDs = append(hv.MissingMBIDs, app.LibraryTrackRow{
			ID:           int64(i + 1),
			Title:        fmt.Sprintf("Track %d", i+1),
			ArtistCredit: "Artist",
			AlbumTitle:   "Album",
		})
	}
	hv.MissingMBIDsTotal = 600
	be := &healthViewBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		hv:             hv,
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	recOverview := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOverview, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health", nil))
	if recOverview.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health status = %d", recOverview.Code)
	}
	ovBody := recOverview.Body.String()
	if strings.Contains(ovBody, "Tracks Missing Release MBID (") || strings.Contains(ovBody, "Corrupt / Zero-Duration Files (") {
		t.Fatalf("overview tab should not render full health tables")
	}

	// Default missing_mbids view groups by album and paginates.
	recAlb := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recAlb, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_mbids", nil))
	if recAlb.Code != http.StatusOK || !strings.Contains(recAlb.Body.String(), "600 track(s)") {
		t.Fatalf("expected album-grouped missing_mbids row with 600 track(s), status=%d", recAlb.Code)
	}

	// Tracks view paginates all 600 tracks without 500-row cap.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_mbids&view=tracks&page=12", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Tracks Missing Release MBID (600)") {
		t.Fatalf("expected total count 600 in /maintenance/health?tab=missing_mbids heading, status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Page 12 of 12 (600 items)") || !strings.Contains(rec.Body.String(), "Track 600") {
		t.Fatalf("expected page 12 of 12 with Track 600 (no 500-row cap)")
	}
}
