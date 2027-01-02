package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type uxTemplatesBackend struct {
	*fakeWebBackend
	searchView app.SearchView
	homeView   app.HomeView
}

func (b *uxTemplatesBackend) GetSearch(_ context.Context, q string) (app.SearchView, error) {
	v := b.searchView
	v.Query = q
	return v, nil
}

func (b *uxTemplatesBackend) GetHome(_ context.Context) (app.HomeView, error) {
	return b.homeView, nil
}

func TestSearchPlainStatusLabels(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	cases := []struct {
		raw  string
		want string
	}{
		{"idle", "Ready"},
		{"loading", "Searching MusicBrainz…"},
		{"ready", "Up to date"},
		{"not_found", "Not found"},
		{"error", "Error"},
	}
	for _, tc := range cases {
		be := &uxTemplatesBackend{
			fakeWebBackend: &fakeWebBackend{guard: guard},
			searchView:     app.SearchView{Status: tc.raw, Scope: "unified"},
		}
		srv, err := NewServer(be, guard)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?scope=unified&q=perfume", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /search status=%d for %q", rec.Code, tc.raw)
		}
		wantBadge := `<span class="badge">` + tc.want + `</span>`
		if !strings.Contains(rec.Body.String(), wantBadge) {
			t.Fatalf("status=%q: expected %q in search page", tc.raw, wantBadge)
		}
	}
}

func TestHomeHealthLinksAndExpandableQueueError(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	be := &uxTemplatesBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		homeView: app.HomeView{
			ActiveQueue: []app.WantedRow{
				{
					ID:         9,
					ArtistName: "Perfume",
					Title:      "GAME",
					Status:     "failed",
					LastError:  "slskd timeout waiting for peer",
				},
			},
			Health: []app.HealthCheckItem{
				{Name: "slskd", OK: false, Detail: "connection refused"},
			},
		},
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<a href="/maintenance/health" class="badge badge-err"`,
		`<details class="queue-reason" title="slskd timeout waiting for peer">`,
		`<div class="queue-reason-detail muted">slskd timeout waiting for peer</div>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in Home HTML", want)
		}
	}
}

func TestCoreJSPausesPollingDuringUserInteraction(t *testing.T) {
	data, err := staticFS.ReadFile("static/core.js")
	if err != nil {
		t.Fatalf("read core.js: %v", err)
	}
	src := string(data)
	for _, want := range []string{
		`window.mdCanPoll = function(el)`,
		`.modal-backdrop.open`,
		`details[open]`,
		`input[type='checkbox']:checked`,
		`target.id === "queue-rows"`,
		`target.id === "mbz-rows"`,
		`target.id === "release-detail-sync-wrap"`,
		`ev.preventDefault()`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("expected %q in static/core.js polling guard", want)
		}
	}
}

func TestQueueRowsOmitShowWindowTopAndDeleteReturnsOOBTabs(t *testing.T) {
	data, err := templateFS.ReadFile("templates/queue_rows.html")
	if err != nil {
		t.Fatalf("read queue_rows.html: %v", err)
	}
	if strings.Contains(string(data), "show:window:top") {
		t.Fatalf("queue_rows.html must not contain show:window:top on row mutations")
	}

	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	be := &fakeWebBackend{guard: guard}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/1/delete", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Current-URL", "http://localhost/activity?tab=queue")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /queue/1/delete status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="activity-tabs"`) || !strings.Contains(body, `hx-swap-oob="outerHTML"`) {
		t.Fatalf("expected OOB #activity-tabs update on HTMX delete, got: %q", body)
	}
}

func TestTemplatesPreserveFilterSortAndPaginationState(t *testing.T) {
	libData, err := templateFS.ReadFile("templates/library.html")
	if err != nil {
		t.Fatalf("read library.html: %v", err)
	}
	lib := string(libData)
	for _, want := range []string{
		`name="view" value="{{.Library.Query.View}}"`,
		`name="limit" value="{{.Library.Pagination.Limit}}"`,
		`{{if .Library.Query.Dismissed}}&dismissed=1{{end}}`,
	} {
		if !strings.Contains(lib, want) {
			t.Fatalf("library.html missing %q", want)
		}
	}

	queueData, err := templateFS.ReadFile("templates/queue.html")
	if err != nil {
		t.Fatalf("read queue.html: %v", err)
	}
	if !strings.Contains(string(queueData), `name="view" value="{{.Activity.CutoffView}}"`) {
		t.Fatalf("queue.html cutoff filter form must preserve view")
	}

	searchData, err := templateFS.ReadFile("templates/search.html")
	if err != nil {
		t.Fatalf("read search.html: %v", err)
	}
	search := string(searchData)
	for _, want := range []string{`&artpage={{.ArtistPagination.Page}}`, `&apage={{.AlbumPagination.Page}}`, `&tpage={{.TrackPagination.Page}}`} {
		if !strings.Contains(search, want) {
			t.Fatalf("search.html polling URL missing %q", want)
		}
	}

	homeData, err := templateFS.ReadFile("templates/home.html")
	if err != nil {
		t.Fatalf("read home.html: %v", err)
	}
	if !strings.Contains(string(homeData), `/activity?tab=queue&amp;filter=failed`) {
		t.Fatalf("home.html Failed Download(s) link must include filter=failed")
	}
}

func TestHealthActionsUseTargetedHTMXWithoutBoostFalse(t *testing.T) {
	data, err := templateFS.ReadFile("templates/health.html")
	if err != nil {
		t.Fatalf("read health.html: %v", err)
	}
	src := string(data)
	if strings.Contains(src, `hx-boost="false"`) {
		t.Fatalf("health.html should not use hx-boost=\"false\" on job/corrupt actions")
	}
	for _, want := range []string{
		`/maintenance/health/jobs/retry-all" class="inline" hx-target="#main-content" hx-select="#main-content" hx-swap="outerHTML"`,
		`/maintenance/health/jobs/{{.ID}}/retry" class="inline" hx-target="#main-content" hx-select="#main-content" hx-swap="outerHTML"`,
		`/maintenance/health/jobs/{{.ID}}/dismiss" class="inline" hx-target="#main-content" hx-select="#main-content" hx-swap="outerHTML"`,
		`/maintenance/health/corrupt/{{.ID}}/retry" class="inline" hx-target="#main-content" hx-select="#main-content" hx-swap="outerHTML"`,
		`/tracks/{{.ID}}/delete" class="inline" hx-target="#main-content" hx-select="#main-content" hx-swap="outerHTML"`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("health.html missing targeted HTMX swap %q", want)
		}
	}
}

func TestMobileTabBarOffsetsFloatingOverlays(t *testing.T) {
	data, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)
	for _, want := range []string{
		`--mobile-tab-h: 48px`,
		`height: var(--mobile-tab-h)`,
		`bottom: calc(var(--dock-h, 2.35rem) + var(--mobile-tab-h) + 0.5rem)`,
		`padding-bottom: calc(6.5rem + var(--mobile-tab-h))`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("app.css missing mobile tab bar offset %q", want)
		}
	}
}

func TestCompactButtonsUseClassInsteadOfInlineMinHeightZero(t *testing.T) {
	cssData, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	if !strings.Contains(string(cssData), ".btn-compact { min-height: 0;") {
		t.Fatalf("app.css must define .btn-compact")
	}
	for _, tpl := range []string{"templates/layout.html", "templates/home.html", "templates/review.html", "templates/duplicates.html", "templates/health.html", "templates/library.html", "templates/_partials.html", "templates/import_sessions_rows.html", "templates/settings_downloaders.html", "templates/settings_schedule.html"} {
		data, err := templateFS.ReadFile(tpl)
		if err != nil {
			t.Fatalf("read %s: %v", tpl, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if (strings.Contains(line, "<button") || strings.Contains(line, "<a ")) && strings.Contains(line, "min-height:0") {
				t.Fatalf("%s still has inline min-height:0 on button/link: %s", tpl, strings.TrimSpace(line))
			}
		}
	}
}

func TestResponsiveTableAndDropdownViewportGuards(t *testing.T) {
	cssData, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssData)
	for _, want := range []string{
		`max-width: calc(100vw - 1.5rem)`,
		`.activity-queue-table th:nth-child(3)`,
		`.activity-mbz-log-table th:nth-child(5)`,
		`.health-corrupt-table th:nth-child(3)`,
		`.health-missing-tags-table th:nth-child(4)`,
	} {
		if !strings.Contains(css, want) {
			t.Fatalf("app.css missing responsive guard %q", want)
		}
	}
	rdData, err := templateFS.ReadFile("templates/release_detail.html")
	if err != nil {
		t.Fatalf("read release_detail.html: %v", err)
	}
	if !strings.Contains(string(rdData), `max-width:calc(100vw - 1.5rem)`) {
		t.Fatalf("release_detail.html edition switcher menu-pop must clamp width to viewport")
	}
}

type blockingMBIDSearchBackend struct {
	*fakeWebBackend
	resolveCalls int
	resolvedURL  string
}

func (b *blockingMBIDSearchBackend) GetSearch(_ context.Context, q string) (app.SearchView, error) {
	return app.SearchView{Query: q, Status: "idle"}, nil
}

func (b *blockingMBIDSearchBackend) ResolveSearchMBIDRemote(_ context.Context, _ string) (app.SearchView, bool) {
	b.resolveCalls++
	return app.SearchView{Status: "ready", ExactTargetURL: b.resolvedURL}, true
}

func TestSearchPageDoesNotBlockOnRemoteMBIDLookup(t *testing.T) {
	const mbid = "11111111-1111-4111-8111-111111111111"
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	be := &blockingMBIDSearchBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		resolvedURL:    "/artists/mbz/" + mbid,
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// SSR GET /search?q=<mbid> must NOT call ResolveSearchMBIDRemote synchronously.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?scope=unified&q="+mbid, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /search?q=%s status=%d", mbid, rec.Code)
	}
	if be.resolveCalls != 0 {
		t.Fatalf("SSR GET /search blocked on ResolveSearchMBIDRemote (%d calls)", be.resolveCalls)
	}
	if !strings.Contains(rec.Body.String(), `hx-get="/search/results?scope=unified&amp;q=`+mbid+`"`) && !strings.Contains(rec.Body.String(), `hx-get="/search/results?scope=unified&q=`+mbid+`"`) {
		t.Fatalf("SSR GET /search must render polling trigger for async MBID resolution")
	}

	// Async poll GET /search/results?q=<mbid> resolves and sends HX-Redirect.
	reqPoll := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search/results?scope=unified&q="+mbid, nil)
	reqPoll.Header.Set("HX-Request", "true")
	recPoll := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recPoll, reqPoll)
	if recPoll.Code != http.StatusOK || be.resolveCalls != 1 {
		t.Fatalf("GET /search/results status=%d resolveCalls=%d", recPoll.Code, be.resolveCalls)
	}
	if got := recPoll.Header().Get("HX-Redirect"); got != "/artists/mbz/"+mbid {
		t.Fatalf("HX-Redirect = %q, want %q", got, "/artists/mbz/"+mbid)
	}
}

type scanProgressOnlyBackend struct {
	*fakeWebBackend
	homeCalls int
	scanCalls int
	scan      app.LibraryScanStatus
}

func (b *scanProgressOnlyBackend) GetHome(_ context.Context) (app.HomeView, error) {
	b.homeCalls++
	return app.HomeView{Scan: b.scan}, nil
}

func (b *scanProgressOnlyBackend) ScanProgress(_ context.Context) app.LibraryScanStatus {
	b.scanCalls++
	return b.scan
}

func TestHomeScanProgressEndpointSkipsGetHome(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	be := &scanProgressOnlyBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		scan:           app.LibraryScanStatus{Scanning: true, Stage: "hashing", Done: 42, Total: 100},
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status/scan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /status/scan status=%d", rec.Code)
	}
	if be.homeCalls != 0 || be.scanCalls != 1 {
		t.Fatalf("expected GET /status/scan to call ScanProgress (1) without GetHome (0); got home=%d scan=%d", be.homeCalls, be.scanCalls)
	}
	body := rec.Body.String()
	for _, want := range []string{`id="home-scan-progress"`, `hx-get="/status/scan"`, `hashing`, `(42 / 100 tracks)`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in /status/scan response: %s", want, body)
		}
	}
}
