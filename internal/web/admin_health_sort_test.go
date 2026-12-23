package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type batch1Backend struct {
	*fakeWebBackend
	jobs              []HealthJobRow
	retriedJobID      int64
	retriedAllJobs    bool
	dismissedJobID    int64
	clearedJobs       bool
	retriedCorruptID  int64
	retriedAllCorrupt bool
	matchedLocalID    int64
	matchedLocalMB    string
	updatedTrackTag   TrackTagUpdate
	replaceAlbCalls   []AlbumReplaceInput
	albCands          []AlbumReplaceCandidate
}

func (b *batch1Backend) GetLibraryHealth(context.Context) (LibraryHealthView, error) {
	return LibraryHealthView{
		Jobs:      b.jobs,
		JobsTotal: len(b.jobs),
		Diagnostics: HealthDiagnostics{
			FailedJobs: len(b.jobs),
		},
	}, nil
}

func (b *batch1Backend) GetLibraryHealthTab(ctx context.Context, _ string, _, _ int) (LibraryHealthView, error) {
	return b.GetLibraryHealth(ctx)
}

func (b *batch1Backend) RetryHealthJob(_ context.Context, id int64) error {
	b.retriedJobID = id
	return nil
}

func (b *batch1Backend) RetryAllHealthJobs(context.Context) (int64, error) {
	b.retriedAllJobs = true
	return int64(len(b.jobs)), nil
}

func (b *batch1Backend) RetryCorruptTrack(_ context.Context, id int64) (bool, error) {
	b.retriedCorruptID = id
	return true, nil
}

func (b *batch1Backend) RetryAllCorruptTracks(context.Context) (int, int, error) {
	b.retriedAllCorrupt = true
	return 2, 1, nil
}

func (b *batch1Backend) DismissHealthJob(_ context.Context, id int64) error {
	b.dismissedJobID = id
	return nil
}

func (b *batch1Backend) ClearHealthJobs(context.Context) (int64, error) {
	b.clearedJobs = true
	return int64(len(b.jobs)), nil
}

func (b *batch1Backend) MatchLocalAlbum(_ context.Context, firstTrackID int64, mbid string) error {
	b.matchedLocalID = firstTrackID
	b.matchedLocalMB = mbid
	return nil
}

func (b *batch1Backend) UpdateTrackTags(_ context.Context, _ int64, upd TrackTagUpdate) error {
	b.updatedTrackTag = upd
	return nil
}

func (b *batch1Backend) SearchAlbumReplaceCandidates(_ context.Context, _ string, _ int64, _ string) ([]AlbumReplaceCandidate, error) {
	return b.albCands, nil
}

func (b *batch1Backend) ReplaceAlbum(_ context.Context, _ string, _ int64, in AlbumReplaceInput) (string, error) {
	b.replaceAlbCalls = append(b.replaceAlbCalls, in)
	return "Queued replacement", nil
}

func TestHealthJobsAndAdminRoutes(t *testing.T) {
	if !isAdminRoute("/maintenance/health/jobs/12/retry") || !isAdminRoute("/maintenance/health/jobs/clear") {
		t.Fatal("expected health job mutation routes to require admin")
	}

	b := &batch1Backend{
		fakeWebBackend: &fakeWebBackend{},
		jobs: []HealthJobRow{{
			ID:          99,
			Kind:        "release_acquire",
			Summary:     "Midori · Aratamemashite",
			Status:      "failed",
			Attempts:    5,
			MaxAttempts: 5,
			Error:       "no matching release",
			UpdatedAt:   "2026-01-01 00:00:00",
		}},
	}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=jobs", nil)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, rec)
	if rw.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health?tab=jobs = %d", rw.Code)
	}
	body := rw.Body.String()
	for _, want := range []string{"#99", "release_acquire", "Midori · Aratamemashite", "no matching release", "/maintenance/health/jobs/99/retry", "/maintenance/health/jobs/99/dismiss", `value="/maintenance/health?tab=jobs&amp;page=1&amp;limit=50"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("health page missing %q", want)
		}
	}

	for _, ep := range []string{"/maintenance/health/jobs/99/retry", "/maintenance/health/jobs/retry-all", "/maintenance/health/jobs/99/dismiss", "/maintenance/health/jobs/clear", "/maintenance/health/corrupt/42/retry", "/maintenance/health/corrupt/retry-all"} {
		pr := httptest.NewRequestWithContext(context.Background(), http.MethodPost, ep, nil)
		pw := httptest.NewRecorder()
		h.ServeHTTP(pw, pr)
		if pw.Code != http.StatusSeeOther {
			t.Fatalf("POST %s = %d", ep, pw.Code)
		}
	}
	if !b.retriedAllJobs || b.retriedCorruptID != 42 || !b.retriedAllCorrupt {
		t.Fatalf("unexpected retry flags: retriedAllJobs=%v corruptID=%d retriedAllCorrupt=%v", b.retriedAllJobs, b.retriedCorruptID, b.retriedAllCorrupt)
	}
	if b.retriedJobID != 99 || b.dismissedJobID != 99 || !b.clearedJobs {
		t.Fatalf("unexpected job callbacks: retry=%d dismiss=%d cleared=%v", b.retriedJobID, b.dismissedJobID, b.clearedJobs)
	}
}

func TestSortLibraryTracksFlat(t *testing.T) {
	tracks := []LibraryTrackRow{
		{TrackRow: TrackRow{ID: 1, Title: "Zeta", ArtistCredit: "Beta", ReleaseMBID: "", QualityLabel: string(judge.TierMP3320)}, AlbumTitle: "Album A", Year: 2020, LastAdded: "2026-01-01"},
		{TrackRow: TrackRow{ID: 2, Title: "Alpha", ArtistCredit: "Zed", ReleaseMBID: "", QualityLabel: string(judge.TierFLACStandard)}, AlbumTitle: "Album Z", Year: 1999, LastAdded: "2026-01-03"},
		{TrackRow: TrackRow{ID: 3, Title: "Middle", ArtistCredit: "Alpha", ReleaseMBID: "", QualityLabel: string(judge.TierFLACHiRes)}, AlbumTitle: "Album A", Year: 2024, LastAdded: "2026-01-02"},
	}

	byTitle := append([]LibraryTrackRow(nil), tracks...)
	app.SortLibraryTracks(byTitle, "title", "asc")
	if byTitle[0].ID != 2 || byTitle[1].ID != 3 || byTitle[2].ID != 1 {
		t.Fatalf("title sort did not flatten across albums: %+v", []int64{byTitle[0].ID, byTitle[1].ID, byTitle[2].ID})
	}

	byArtist := append([]LibraryTrackRow(nil), tracks...)
	app.SortLibraryTracks(byArtist, "alb_artist", "asc")
	if byArtist[0].ID != 3 || byArtist[1].ID != 1 || byArtist[2].ID != 2 {
		t.Fatalf("artist sort wrong: %+v", []int64{byArtist[0].ID, byArtist[1].ID, byArtist[2].ID})
	}

	byYear := append([]LibraryTrackRow(nil), tracks...)
	app.SortLibraryTracks(byYear, "year", "desc")
	if byYear[0].ID != 3 || byYear[1].ID != 1 || byYear[2].ID != 2 {
		t.Fatalf("year sort wrong: %+v", []int64{byYear[0].ID, byYear[1].ID, byYear[2].ID})
	}

	byQual := append([]LibraryTrackRow(nil), tracks...)
	app.SortLibraryTracks(byQual, "quality", "desc")
	if byQual[0].ID != 3 || byQual[1].ID != 2 || byQual[2].ID != 1 {
		t.Fatalf("quality sort wrong: %+v", []int64{byQual[0].ID, byQual[1].ID, byQual[2].ID})
	}
}

func TestLocalMatchAndAlbumReplaceAndStyleguideCSS(t *testing.T) {
	relMBID := "11111111-1111-1111-1111-111111111111"
	b := &batch1Backend{
		fakeWebBackend: &fakeWebBackend{guard: tagger.NewPathGuard([]string{t.TempDir()}, nil)},
		albCands: []AlbumReplaceCandidate{{
			Source:         "slskd",
			Peer:           "flacpeer",
			Dir:            "Music/Midori",
			FileCount:      10,
			AvgBitrateKbps: 980,
			Ext:            ".flac",
			SampleFiles:    []string{"01.flac"},
		}},
	}
	srv, err := NewServer(b, b.guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Local album match
	form := url.Values{"target_release_mbid": {relMBID}}
	mReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/albums/local/42/match", strings.NewReader(form.Encode()))
	mReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mw := httptest.NewRecorder()
	h.ServeHTTP(mw, mReq)
	if mw.Code != http.StatusSeeOther || b.matchedLocalID != 42 || b.matchedLocalMB != relMBID {
		t.Fatalf("local album match code=%d id=%d mbid=%q", mw.Code, b.matchedLocalID, b.matchedLocalMB)
	}

	// Track tags accepts release_mbid
	tForm := url.Values{"title": {"Track"}, "release_mbid": {relMBID}}
	tReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/5/tags", strings.NewReader(tForm.Encode()))
	tReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tw := httptest.NewRecorder()
	h.ServeHTTP(tw, tReq)
	if tw.Code != http.StatusSeeOther || b.updatedTrackTag.ReleaseMBID != relMBID {
		t.Fatalf("track tags code=%d rel=%q", tw.Code, b.updatedTrackTag.ReleaseMBID)
	}

	// Album replace candidates & POST
	cw := httptest.NewRecorder()
	h.ServeHTTP(cw, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/42/replace/candidates?q=Midori", nil))
	if cw.Code != http.StatusOK || !strings.Contains(cw.Body.String(), "flacpeer") || !strings.Contains(cw.Body.String(), "Use Folder") {
		t.Fatalf("candidates unexpected code=%d body=%q", cw.Code, cw.Body.String())
	}

	rForm := url.Values{"mode": {"manual"}, "peer": {"flacpeer"}, "dir": {"Music/Midori"}}
	rw := httptest.NewRecorder()
	rReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/"+relMBID+"/replace", strings.NewReader(rForm.Encode()))
	rReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(rw, rReq)
	if rw.Code != http.StatusSeeOther || len(b.replaceAlbCalls) != 1 || b.replaceAlbCalls[0].Peer != "flacpeer" {
		t.Fatalf("replace album failed code=%d calls=%+v", rw.Code, b.replaceAlbCalls)
	}

	// Verify STYLEGUIDE CSS invariants: no translateY/scale animations in app.css
	cssW := httptest.NewRecorder()
	h.ServeHTTP(cssW, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/app.css", nil))
	if cssW.Code != http.StatusOK {
		t.Fatalf("static app.css code=%d", cssW.Code)
	}
	css := cssW.Body.String()
	for _, bad := range []string{"translateY(", "scale(0.98)"} {
		if strings.Contains(css, bad) {
			t.Fatalf("app.css violates STYLEGUIDE box-geometry/motion rule with %q", bad)
		}
	}
	if !strings.Contains(css, ".page-header-card") {
		t.Fatal("app.css missing .page-header-card")
	}
}
