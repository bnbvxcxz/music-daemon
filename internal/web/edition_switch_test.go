package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubEditionSwitchBackend struct {
	*fakeWebBackend
	detail app.ReleaseDetailView
}

func (s *stubEditionSwitchBackend) GetReleaseDetail(_ context.Context, _ string) (app.ReleaseDetailView, error) {
	return s.detail, nil
}

func TestReleaseDetailEditionSwitcherUsesPreviewModal(t *testing.T) {
	const curMBID = "11111111-1111-1111-1111-111111111111"
	const altMBID = "22222222-2222-2222-2222-222222222222"
	const rgMBID = "33333333-3333-3333-3333-333333333333"

	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         curMBID,
				Title:        "Test Album",
				ArtistCredit: "Test Artist",
			},
			ReleaseGroupMBID: rgMBID,
			TotalDiscs:       1,
			Editions: []domain.Release{
				{MBID: curMBID, Title: "Test Album", Disambiguation: "Original", TrackCount: 10},
				{MBID: altMBID, Title: "Test Album", Disambiguation: "Deluxe", TrackCount: 14},
			},
			Tracks: []app.TrackRow{
				{ID: 1, Title: "Track 1", Owned: true},
			},
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+curMBID, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()

	if !strings.Contains(body, `data-ui-action="preview-switch-edition"`) {
		t.Fatal("expected edition dropdown to render preview-switch-edition button")
	}
	if !strings.Contains(body, `id="switch-edition-modal"`) {
		t.Fatal("expected #switch-edition-modal confirmation modal")
	}
	if !strings.Contains(body, "Apply edition to owned tracks") {
		t.Fatal("expected explicit 'Apply edition to owned tracks' confirmation label")
	}
	if strings.Contains(body, "#2a3140") {
		t.Fatal("unexpected hardcoded #2a3140 dark-mode color in release_detail.html")
	}
	// Dropdown must not contain an immediate form per edition item.
	if strings.Count(body, `/switch-edition"`) != 1 {
		t.Fatalf("expected exactly 1 switch-edition form (inside confirmation modal), got %d", strings.Count(body, `/switch-edition"`))
	}
	if !strings.Contains(body, `data-target-discs="`) {
		t.Fatal("expected edition switcher button to include data-target-discs")
	}
	if !strings.Contains(body, `data-ignore-cutoff="`) || !strings.Contains(body, `data-ignore-mb="`) {
		t.Fatal("expected track row to include data-ignore-cutoff and data-ignore-mb")
	}
}

func TestReleaseDetailExternalLinksAndTwoTierEditions(t *testing.T) {
	const (
		relStdWhite = "11111111-1111-4111-8111-111111111111"
		relStdRed   = "22222222-2222-4222-8222-222222222222"
		relDeluxe   = "33333333-3333-4333-8333-333333333333"
		rgMBID      = "44444444-4444-4444-8444-444444444444"
	)

	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         relStdWhite,
				Title:        "Edition Album",
				ArtistCredit: "Edition Artist",
				ReleaseDate:  "2020-05-01",
			},
			ReleaseGroupMBID: rgMBID,
			TotalDiscs:       1,
			InLibraryEditions: map[string]bool{
				relStdWhite: true,
				relDeluxe:   true,
			},
			Editions: []domain.Release{
				{MBID: relStdWhite, Title: "Edition Album", DiscCount: 1, TrackCount: 10, Format: "Vinyl", Disambiguation: "white vinyl", ReleaseDate: "2020-05-01", Country: "US"},
				{MBID: relStdRed, Title: "Edition Album", DiscCount: 1, TrackCount: 10, Format: "Vinyl", Disambiguation: "red vinyl", ReleaseDate: "2020-05-01", Country: "EU"},
				{MBID: relDeluxe, Title: "Edition Album", DiscCount: 2, TrackCount: 14, Format: "CD", Disambiguation: "Deluxe", ReleaseDate: "2021-01-01", Country: "JP"},
			},
			Tracks: make([]app.TrackRow, 10),
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relStdWhite, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`https://musicbrainz.org/release/` + relStdWhite,
		`https://listenbrainz.org/release/` + relStdWhite + `/`,
		"MB ↗",
		"LB ↗",
		"10 tracks · 2020",
		"2 discs · 14 tracks · 2021",
		"+4 tracks",
		"Pressings (2)",
		">Owned<",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in release_detail HTML", want)
		}
	}

	// Fallback to release-group links when no release MBID is selected.
	backend.detail.Release.MBID = ""
	backend.detail.IsReleaseGroupView = true
	rgRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rgRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relStdWhite, nil))
	rgBody := rgRec.Body.String()
	for _, want := range []string{
		`https://musicbrainz.org/release-group/` + rgMBID,
		`https://listenbrainz.org/release-group/` + rgMBID + `/`,
	} {
		if !strings.Contains(rgBody, want) {
			t.Errorf("missing fallback RG link %q in release_detail HTML", want)
		}
	}
}

func TestReleaseDetailEmptyMBIDGuards(t *testing.T) {
	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				Title:        "Orphan RG",
				ArtistCredit: "Test Artist",
			},
			ReleaseGroupMBID:   "33333333-3333-3333-3333-333333333333",
			IsReleaseGroupView: true,
			HasWritable:        true,
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/release-groups/mbz/33333333-3333-3333-3333-333333333333", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, bad := range []string{`/releases/mbz//tags`, `/releases/mbz//cover`, `/releases/mbz//match`, `/releases/mbz//reassign`} {
		if strings.Contains(body, bad) {
			t.Fatalf("unexpected empty-MBID release URL %q in rendered HTML", bad)
		}
	}
}

func TestAPIAlbumTracksEndpoints(t *testing.T) {
	const curMBID = "11111111-1111-1111-1111-111111111111"
	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         curMBID,
				Title:        "Test Album",
				ArtistCredit: "Test Artist",
			},
			Tracks: []app.TrackRow{
				{ID: 42, Title: "Owned Track", Owned: true},
				{ID: 0, Title: "Missing Track", Owned: false},
			},
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/releases/mbz/"+curMBID+"/tracks", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"id":42`) || !strings.Contains(body, `"Owned Track"`) || strings.Contains(body, `"Missing Track"`) {
		t.Fatalf("unexpected /api/releases/mbz/.../tracks body: %s", body)
	}
}

type failingSubsonicBackend struct {
	*fakeWebBackend
}

func (failingSubsonicBackend) TriggerSubsonicScan(context.Context) (subsonic.ScanStatus, error) {
	return subsonic.ScanStatus{}, errors.New("subsonic unreachable")
}

func TestSubsonicScanErrorReturnsNon2xx(t *testing.T) {
	srv, err := NewServer(failingSubsonicBackend{fakeWebBackend: &fakeWebBackend{}}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/subsonic/scan", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("expected non-2xx status on Subsonic scan failure, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("HX-Trigger"), "showToast") {
		t.Fatalf("expected HX-Trigger showToast header on failure, got %q", rec.Header().Get("HX-Trigger"))
	}
}

func TestSourceBadgesAndAcoustIDLockRendered(t *testing.T) {
	const curMBID = "11111111-1111-1111-1111-111111111111"
	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         curMBID,
				Title:        "Test Album",
				ArtistCredit: "Test Artist",
			},
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+curMBID, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`id="et-title-src"`, `id="et-rec-src"`, `id="et-rel-src"`, `id="et-revert-btn"`, `id="match-target-src"`, `id="match-target-revert"`, `id="match-album-acoustid-results"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in rendered release detail page", want)
		}
	}
}

type stubArtistDetailBackend struct {
	*fakeWebBackend
	detail app.ArtistDetailView
}

func (s *stubArtistDetailBackend) GetArtistDetail(_ context.Context, _ string) (app.ArtistDetailView, error) {
	return s.detail, nil
}

func TestArtistDetailLocalViewStaysOnMBZRoute(t *testing.T) {
	const artMBID = "44444444-4444-4444-8444-444444444444"
	backend := &stubArtistDetailBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ArtistDetailView{
			Artist: app.ArtistRow{
				MBID:     artMBID,
				Name:     "Perfume",
				RuleMode: "preset",
			},
			Profile: mb.ArtistProfile{
				MBID: artMBID,
				Name: "Perfume",
			},
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	// ?show_mb=0 must not bounce matched artist to /artists/local?name=...
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artMBID+"?show_mb=0", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (no ping-pong redirect), got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "/artists/mbz/"+artMBID) || !strings.Contains(body, "tab=library") || strings.Contains(body, "Remote MBZ View") {
		t.Fatalf("expected unified tabs to stay on /artists/mbz/%s with tab=library", artMBID)
	}
	if !strings.Contains(body, "<details class=\"drawer\"") {
		t.Fatal("expected Monitoring Rules to be collapsed inside details.drawer")
	}
}

func TestReleaseDetailSingleHeroAndGroupedMenu(t *testing.T) {
	const curMBID = "11111111-1111-1111-1111-111111111111"
	const altMBID = "22222222-2222-2222-2222-222222222222"
	const rgMBID = "33333333-3333-3333-3333-333333333333"
	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         curMBID,
				Title:        "Single Hero Album",
				ArtistCredit: "Test Artist",
			},
			ReleaseGroupMBID: rgMBID,
			FirstTrackID:     1,
			HasWritable:      true,
			Tracks: []TrackRow{
				{ID: 1, TrackNumber: 1, DiscNumber: 1, Title: "Track 1", ArtistCredit: "Test Artist", Owned: true},
			},
			Editions: []domain.Release{
				{MBID: curMBID, Title: "Single Hero Album"},
				{MBID: altMBID, Title: "Single Hero Album", Disambiguation: "Deluxe"},
			},
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+curMBID, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Count(body, `<h1 style="margin:0;">Single Hero Album</h1>`) != 1 || strings.Contains(body, `<h2 style="margin:0;">Single Hero Album</h2>`) {
		t.Fatal("expected single h1 hero title without duplicate h2")
	}
	if !strings.Contains(body, "All Pressings →") {
		t.Fatal("expected All Pressings link inside Edition Switcher footer")
	}
	for _, grp := range []string{">Metadata<", ">Files &amp; Audio<", ">External<", ">Danger<"} {
		if !strings.Contains(body, grp) {
			t.Fatalf("expected grouped menu label %s", grp)
		}
	}
	if strings.Contains(body, "let matchAlbumAidSeq") || strings.Contains(body, "let matchAlbumAidCtrl") {
		t.Fatal("release_detail.html must use var instead of top-level let for HTMX re-navigation safety")
	}
}

func TestMatchAlbumModalPreservesRGViewRedirect(t *testing.T) {
	const curMBID = "11111111-1111-1111-1111-111111111111"
	const rgMBID = "33333333-3333-3333-3333-333333333333"

	backend := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release: domain.Release{
				MBID:         curMBID,
				Title:        "Test Album",
				ArtistCredit: "Test Artist",
			},
			ReleaseGroupMBID:   rgMBID,
			IsReleaseGroupView: true,
			HasWritable:        true,
		},
	}
	srv, err := NewServer(backend, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+curMBID, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="match-album-form"`) || !strings.Contains(body, `name="redirect"`) {
		t.Fatal("expected match-album-form to include hidden redirect input in release-group view")
	}
	for _, want := range []string{
		`id="reassign-collision-warn"`,
		`flex-wrap:wrap`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected reassign modal to include %q", want)
		}
	}
	jsBytes, err := os.ReadFile("static/release_detail.js")
	if err != nil || !strings.Contains(string(jsBytes), "checkReassignCollisions") {
		t.Fatalf("expected static/release_detail.js to include checkReassignCollisions (err=%v)", err)
	}
}
