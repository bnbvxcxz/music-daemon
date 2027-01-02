package web

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type countingStubDriver struct {
	queries *atomic.Int64
}

func (d *countingStubDriver) Open(string) (driver.Conn, error) {
	return &countingStubConn{queries: d.queries}, nil
}

type countingStubConn struct{ queries *atomic.Int64 }

func (c *countingStubConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unused") }
func (c *countingStubConn) Close() error                        { return nil }
func (c *countingStubConn) Begin() (driver.Tx, error)           { return &countingStubTx{}, nil }
func (c *countingStubConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.queries.Add(1)
	return &countingEmptyRows{}, nil
}

func (c *countingStubConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	c.queries.Add(1)
	return driver.RowsAffected(0), nil
}

type countingStubTx struct{}

func (t *countingStubTx) Commit() error   { return nil }
func (t *countingStubTx) Rollback() error { return nil }

type countingEmptyRows struct{}

func (r *countingEmptyRows) Columns() []string           { return []string{"c"} }
func (r *countingEmptyRows) Close() error                { return nil }
func (r *countingEmptyRows) Next(_ []driver.Value) error { return io.EOF }

func TestETagAnd304NotModifiedStaticAndCover(t *testing.T) {
	mbid := "11111111-1111-4111-8111-111111111111"
	fb := &fakeWebBackend{}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Static asset ETag -> 304 Not Modified.
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil)
	rec1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("ETag") == "" {
		t.Fatalf("static core.js = %d, etag=%q", rec1.Code, rec1.Header().Get("ETag"))
	}
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil)
	req2.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("static conditional GET = %d, want 304", rec2.Code)
	}

	// 2. Local cover ETag -> 304 Not Modified.
	covPath := filepath.Join(t.TempDir(), "cover.jpg")
	if err := os.WriteFile(covPath, []byte("fake-jpeg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/"+mbid, nil)
	rec3 := httptest.NewRecorder()
	serveCoverFileWithCache(rec3, req3, covPath)
	if rec3.Code != http.StatusOK || rec3.Header().Get("ETag") == "" {
		t.Fatalf("cover GET = %d, etag=%q", rec3.Code, rec3.Header().Get("ETag"))
	}
	req4 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/"+mbid, nil)
	req4.Header.Set("If-None-Match", rec3.Header().Get("ETag"))
	rec4 := httptest.NewRecorder()
	serveCoverFileWithCache(rec4, req4, covPath)
	if rec4.Code != http.StatusNotModified {
		t.Fatalf("cover conditional GET = %d, want 304", rec4.Code)
	}
	req5 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/"+mbid, nil)
	req5.Header.Set("If-None-Match", `"other", W/`+rec3.Header().Get("ETag"))
	rec5 := httptest.NewRecorder()
	serveCoverFileWithCache(rec5, req5, covPath)
	if rec5.Code != http.StatusNotModified {
		t.Fatalf("cover weak/multi ETag conditional GET = %d, want 304", rec5.Code)
	}
}

func TestLibraryAndHealthNonNPlusOneQueryBudget(t *testing.T) {
	var qCount atomic.Int64
	drvName := fmt.Sprintf("counting_stub_%d", qCount.Load())
	sql.Register(drvName, &countingStubDriver{queries: &qCount})
	db, err := sql.Open(drvName, "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sb := NewStoreBackend(context.Background(), store.New(db), nil, nil, nil)
	ctx := context.Background()
	cases := []struct {
		name  string
		maxQ  int64
		probe func()
	}{
		{"library", 10, func() { _, _ = sb.GetLibrary(ctx, LibraryQuery{Tab: "albums"}) }},
		{"search", 12, func() { _, _ = sb.GetSearch(ctx, "test") }},
		{"activity", 10, func() { _, _ = sb.GetActivity(ctx, "queue", "") }},
		{"health", 10, func() { _, _ = sb.GetLibraryHealth(ctx, "overview", 1, 50) }},
		{"stats", 10, func() { _, _ = sb.GetStats(ctx, "") }},
		{"duplicates", 10, func() { _, _ = sb.GetDuplicatesView(ctx) }},
		{"footer_status", 4, func() { _ = sb.FooterStatus(ctx) }},
	}
	for _, tc := range cases {
		qCount.Store(0)
		tc.probe()
		if got := qCount.Load(); got > tc.maxQ {
			t.Fatalf("%s query count = %d, want <= %d (non-N+1)", tc.name, got, tc.maxQ)
		}
	}
	// Cached FooterStatus and GetSettings repeats must issue 0 DB queries.
	qCount.Store(0)
	_ = sb.FooterStatus(ctx)
	if got := qCount.Load(); got != 0 {
		t.Fatalf("cached FooterStatus query count = %d, want 0", got)
	}
	_, _ = sb.GetSettings(ctx)
	qCount.Store(0)
	_, _ = sb.GetSettings(ctx)
	if got := qCount.Load(); got != 0 {
		t.Fatalf("cached GetSettings query count = %d, want 0", got)
	}
}

type perfBudgetBackend struct {
	*fakeWebBackend
	lib LibraryView
}

func (p *perfBudgetBackend) GetLibrary(context.Context, LibraryQuery) (LibraryView, error) {
	return p.lib, nil
}

func (p *perfBudgetBackend) GetSearch(_ context.Context, q string) (SearchView, error) {
	return SearchView{
		Query:       q,
		Scope:       "local",
		Status:      "ready",
		LocalAlbums: p.lib.Albums,
		LocalTracks: p.lib.Tracks,
	}, nil
}

func TestPaginatedViewsHTMLAndRowBudgets(t *testing.T) {
	const totalItems = 300
	tracks := make([]LibraryTrackRow, totalItems)
	albums := make([]LibraryAlbumRow, totalItems)
	wanted := make([]WantedRow, totalItems)
	for i := 0; i < totalItems; i++ {
		tracks[i] = LibraryTrackRow{
			TrackRow: TrackRow{
				ID:           int64(i + 1),
				Path:         fmt.Sprintf("/music/Artist/Album/%03d.flac", i+1),
				Title:        fmt.Sprintf("Track %03d", i+1),
				ArtistCredit: "Artist",
				QualityLabel: "FLAC",
				Owned:        true,
			},
			AlbumArtist: "Artist",
			AlbumTitle:  fmt.Sprintf("Album %03d", i+1),
		}
		albums[i] = LibraryAlbumRow{
			FirstTrackID: int64(i + 1),
			Title:        fmt.Sprintf("Album %03d", i+1),
			AlbumArtist:  "Artist",
			TrackCount:   10,
			Quality:      "FLAC",
			DetailURL:    fmt.Sprintf("/albums/local/%d", i+1),
		}
		wanted[i] = WantedRow{
			ID:         int64(i + 1),
			Kind:       "release",
			ArtistName: "Artist",
			Title:      fmt.Sprintf("Wanted %03d", i+1),
			Status:     "pending",
		}
	}

	fb := &perfBudgetBackend{
		fakeWebBackend: &fakeWebBackend{wanted: wanted},
		lib: LibraryView{
			Albums:      albums,
			Tracks:      tracks,
			AlbumCount:  totalItems,
			TrackCount:  totalItems,
			ArtistCount: 1,
		},
	}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. /search with 300 local tracks and 300 local albums must paginate to <= 50 tracks and <= 48 albums.
	recSearch := httptest.NewRecorder()
	h.ServeHTTP(recSearch, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?scope=local&q=Track", nil))
	if recSearch.Code != http.StatusOK {
		t.Fatalf("GET /search = %d", recSearch.Code)
	}
	bodySearch := recSearch.Body.String()
	if rows := strings.Count(bodySearch, "<tr "); rows > 55 {
		t.Fatalf("/search rendered %d <tr> rows, want <= 55 (paginated)", rows)
	}
	if forms := strings.Count(bodySearch, "<form "); forms > 65 {
		t.Fatalf("/search rendered %d <form> elements, want <= 65", forms)
	}
	if len(bodySearch) > 256*1024 {
		t.Fatalf("/search HTML size = %d bytes, want <= 256 KiB", len(bodySearch))
	}
	if !strings.Contains(bodySearch, "Page 1 of 6 (") || !strings.Contains(bodySearch, "tracks)") {
		t.Fatalf("/search missing track pagination footer")
	}

	// 2. /library?tab=overview must stay compact (<= 12 album cards).
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=overview", nil))
	if recLib.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=overview = %d", recLib.Code)
	}
	if cards := strings.Count(recLib.Body.String(), "album-card"); cards > 12 {
		t.Fatalf("/library?tab=overview rendered %d album cards, want <= 12", cards)
	}
}

func TestScannerDefaultConcurrencyBounded(t *testing.T) {
	sc := scanner.New(scanner.RootConfig{}, nil)
	if got := sc.Concurrency(); got != scanner.DefaultScanConcurrency {
		t.Fatalf("default scanner concurrency = %d, want %d", got, scanner.DefaultScanConcurrency)
	}
	if got := sc.WithConcurrency(64).Concurrency(); got > 16 {
		t.Fatalf("clamped scanner concurrency = %d, want <= 16", got)
	}
}

func TestMBZSyncTabAndSaturationFooterAndEscBulkBar(t *testing.T) {
	fb := &fakeWebBackend{}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. /activity?tab=mbz_sync renders MBZ Activity tab.
	recAct := httptest.NewRecorder()
	h.ServeHTTP(recAct, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/activity?tab=mbz_sync", nil))
	if recAct.Code != http.StatusOK || !strings.Contains(recAct.Body.String(), "MBZ Activity") {
		t.Fatalf("GET /activity?tab=mbz_sync = %d, missing MBZ Activity tab", recAct.Code)
	}

	// 2. Slow HTTP request recording surfaces saturation pill in #status-footer.
	srv.recordSlowRequest(http.MethodGet, "/library", 1500*time.Millisecond)
	recFooter := httptest.NewRecorder()
	h.ServeHTTP(recFooter, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status/footer", nil))
	if recFooter.Code != http.StatusOK || !strings.Contains(recFooter.Body.String(), "Slow responses (1)") {
		t.Fatalf("GET /status/footer = %d, missing Slow responses pill: %s", recFooter.Code, recFooter.Body.String())
	}

	// 3. core.js OverlayManager.closeTop handles bulk bar dismissal on Esc.
	coreJS, err := staticFS.ReadFile("static/core.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"album-bulk-bar", "track-bulk-bar", "artist-bulk-bar"} {
		if !strings.Contains(string(coreJS), id) {
			t.Fatalf("core.js missing Esc dismissal check for %s", id)
		}
	}
}

func TestDefaultPresetsAndConfigSanity(t *testing.T) {
	// 1. UI theme CSS tokens & validateThemeVars completeness.
	cssBytes, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(cssBytes)
	for _, tok := range []string{"--bg:", "--fg:", "--muted:", "--card:", "--sidebar:", "--border:", "--accent:", "--danger:", "--ok:", "--warn:", `data-theme="default-light"`} {
		if !strings.Contains(css, tok) {
			t.Fatalf("app.css missing required theme token %q", tok)
		}
	}
	coreJS, err := staticFS.ReadFile("static/core.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(coreJS), "function validateThemeVars(") || !strings.Contains(string(coreJS), "MD_THEME_KEYS") {
		t.Fatal("core.js missing validateThemeVars / MD_THEME_KEYS")
	}
	if !strings.Contains(string(coreJS), "function updateColorScheme(") || !strings.Contains(string(coreJS), `"light dark"`) || !strings.Contains(string(coreJS), "style.colorScheme") {
		t.Fatal("core.js missing dynamic color-scheme reporting for system/light/dark")
	}
	layoutBytes, err := templateFS.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	layoutStr := string(layoutBytes)
	if !strings.Contains(layoutStr, `<meta name="color-scheme" content="light dark">`) || !strings.Contains(layoutStr, "style.colorScheme") {
		t.Fatal("layout.html missing dynamic color-scheme meta/style initialization")
	}

	// 2. Default QualityProfile & UpgradePolicy safety defaults.
	pol := DefaultUpgradePolicy()
	if pol.Enabled {
		t.Fatal("expected DefaultUpgradePolicy().Enabled to be false")
	}
	if !pol.SkipReadOnly || !pol.RequireReleaseMBID {
		t.Fatalf("expected safe UpgradePolicy defaults (SkipReadOnly=true, RequireReleaseMBID=true), got %+v", pol)
	}
	prof := judge.DefaultQualityProfile()
	if judge.RankTier(judge.TierFLACStandard, prof) >= judge.RankTier(judge.TierMP3320, prof) {
		t.Fatalf("expected FLAC ranked ahead of MP3 320 in DefaultQualityProfile")
	}

	// 3. DefaultDownloaderConfig, DefaultDirectoryConfig, and NormalizeSortQuery.
	dl := DefaultDownloaderConfig()
	if len(dl.Priority) == 0 || !dl.IsSourceEnabled("slskd") {
		t.Fatalf("expected non-empty Priority and enabled slskd in DefaultDownloaderConfig, got %+v", dl)
	}
	if err := app.ValidateDirectoryConfig(app.DirectoryConfig{}); err == nil {
		t.Fatal("expected ValidateDirectoryConfig(empty) to return validation error")
	}
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	if sv, err := sb.GetSettings(context.Background()); err != nil || sv.UpgradePolicy.Enabled {
		t.Fatalf("unexpected fresh GetSettings = (%+v, %v)", sv, err)
	}
	nq := app.NormalizeSortQuery(LibraryQuery{})
	if nq.Tab != "overview" || nq.Sort == "" || nq.Dir == "" {
		t.Fatalf("unexpected NormalizeSortQuery(empty) = %+v", nq)
	}
}

func BenchmarkLibraryAggregator250k(b *testing.B) {
	const n = 250000
	tracks := make([]LibraryTrackRow, n)
	for i := 0; i < n; i++ {
		albIdx := i / 12
		artIdx := albIdx / 8
		tracks[i] = LibraryTrackRow{
			TrackRow: TrackRow{
				ID:           int64(i + 1),
				Path:         fmt.Sprintf("/synthetic/artist-%d/album-%d/%02d.flac", artIdx, albIdx, (i%12)+1),
				DiscNumber:   1,
				TrackNumber:  (i % 12) + 1,
				Title:        fmt.Sprintf("Track %d", i),
				ArtistCredit: fmt.Sprintf("Artist %d", artIdx),
				QualityLabel: "FLAC",
				Owned:        true,
			},
			AlbumArtist: fmt.Sprintf("Artist %d", artIdx),
			AlbumTitle:  fmt.Sprintf("Album %d", albIdx),
			Year:        2020 + (albIdx % 5),
			Genres:      "Electronic; Ambient",
			LastAdded:   "2026-12-13 00:00",
			CTime:       "2026-12-13 00:00",
		}
	}
	ctx := context.Background()
	q := LibraryQuery{Tab: "albums", Sort: "album", Dir: "asc", Page: 1, Limit: 48}
	b.ResetTimer()
	for b.Loop() {
		agg := app.NewLibraryAggregator()
		for i := range tracks {
			ak := app.ComputeLibraryAlbumKey(tracks[i], false, nil)
			agg.AddTrack(ctx, tracks[i], ak, "album_artists", nil)
		}
		albums, _, _ := agg.BuildSorted(q)
		_, _ = PaginateSlice(albums, q.Page, q.Limit, 48)
	}
}

func TestStructuralCodebaseAndTemplateGuards(t *testing.T) {
	// 1. Verify no template background poll targets #main-content, and hx-select="unset" carries hx-disinherit.
	tmplFiles, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	idRe := regexp.MustCompile(`id="([A-Za-z0-9_-]+)"`)
	hxTargetRe := regexp.MustCompile(`hx-target="#([A-Za-z0-9_-]+)"`)
	hxGetMutRe := regexp.MustCompile(`(?:hx-get|<a[^>]+href)="[^"]*(?:/delete|/purge|/undo|/unmatch|/library/scan|/settings/subsonic/scan|/sync-starred|/toggle-|/blacklist-retry|/ytdlp|/force-import)`)
	hxDangerRe := regexp.MustCompile(`<button[^>]*hx-post="[^"]*(?:/delete|/purge)"[^>]*>`)

	knownIDs := make(map[string]bool)
	var layoutHTML string
	tmplContents := make(map[string]string, len(tmplFiles))
	for _, tf := range tmplFiles {
		raw, rErr := os.ReadFile(tf)
		if rErr != nil {
			t.Fatalf("read %s: %v", tf, rErr)
		}
		src := string(raw)
		tmplContents[tf] = src
		if filepath.Base(tf) == "layout.html" {
			layoutHTML = src
		}
		for _, m := range idRe.FindAllStringSubmatch(src, -1) {
			knownIDs[m[1]] = true
		}
	}
	if !strings.Contains(layoutHTML, `id="flash-toast-stack"`) || !strings.Contains(layoutHTML, `id="upload-float-popup"`) {
		t.Errorf("layout.html must declare #flash-toast-stack and #upload-float-popup")
	}

	for _, tf := range tmplFiles {
		src := tmplContents[tf]
		for i, line := range strings.Split(src, "\n") {
			if strings.Contains(line, `hx-trigger="every `) && strings.Contains(line, `hx-target="#main-content"`) {
				t.Errorf("%s:%d background poll must never target #main-content", tf, i+1)
			}
			if strings.Contains(line, `hx-select="unset"`) && !strings.Contains(line, `hx-disinherit="hx-select hx-target hx-swap"`) {
				t.Errorf("%s:%d hx-select=\"unset\" must also set hx-disinherit=\"hx-select hx-target hx-swap\"", tf, i+1)
			}
			if hxGetMutRe.MatchString(line) {
				t.Errorf("%s:%d mutating route used on hx-get or <a href>", tf, i+1)
			}
			for _, bm := range hxDangerRe.FindAllString(line, -1) {
				if !strings.Contains(bm, "hx-confirm=") {
					t.Errorf("%s:%d destructive hx-post button missing hx-confirm", tf, i+1)
				}
			}
			for _, tm := range hxTargetRe.FindAllStringSubmatch(line, -1) {
				if !knownIDs[tm[1]] {
					t.Errorf("%s:%d hx-target=#%s does not resolve to any template id", tf, i+1, tm[1])
				}
			}
		}
	}

	// 2. Verify no non-test file in internal/app or internal/worker calls unbounded .Tracks().ListTracks(.
	for _, dir := range []string{filepath.Join("..", "app"), filepath.Join("..", "worker")} {
		goFiles, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}
		for _, gf := range goFiles {
			if strings.HasSuffix(gf, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(gf)
			if err != nil {
				t.Fatalf("read %s: %v", gf, err)
			}
			if strings.Contains(string(raw), `.Tracks().ListTracks(`) {
				t.Errorf("%s calls unbounded .Tracks().ListTracks(); use a targeted or paginated query", gf)
			}
		}
	}
}
