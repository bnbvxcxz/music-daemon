package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func newUXTestServer(t *testing.T) (*StoreBackend, http.Handler) {
	t.Helper()
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: tmp, StagingRoot: tmp})
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	return sb, srv.Handler()
}

func TestUXToastCoreJSAndInlineBadges(t *testing.T) {
	_, h := newUXTestServer(t)

	// 1. core.js includes toast deduplication, 3-toast cap, err auto-dismiss, htmx:afterSettle, and no redirect in syncLibraryPrefs.
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /static/core.js status = %d", jsRec.Code)
	}
	js := jsRec.Body.String()
	for _, want := range []string{"findMatchingToast", "capFlashToastStack", "htmx:afterSettle", "8000 : 4500", "md_search_scope", "md_slskd_throttle_dismissed"} {
		if !strings.Contains(js, want) {
			t.Fatalf("core.js missing %q", want)
		}
	}
	if strings.Contains(js, `window.mdNavigate("/library?"`) {
		t.Fatalf("syncLibraryPrefs should not perform client-side redirect")
	}
	if strings.Index(js, "const bindTransientCleanup") > strings.Index(js, "window.mdNavigate =") {
		t.Fatalf("bindTransientCleanup must be hoisted above window.mdNavigate")
	}
	if strings.Count(js, `if (form.dataset.confirm &&`) != 1 {
		t.Fatalf("expected exactly 1 submit data-confirm listener in core.js, got %d", strings.Count(js, `if (form.dataset.confirm &&`))
	}
	if !strings.Contains(js, `[data-ui-action="player-queue-pop"]`) || !strings.Contains(js, `isErr ? "alert" : "status"`) {
		t.Fatalf("core.js missing queue-pop selector or alert role")
	}
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/player.js", nil))
	pJS := pRec.Body.String()
	if strings.Contains(pJS, "playNextTrack") || strings.Contains(pJS, "playPrevTrack") || !strings.Contains(pJS, "nextAudioTrack(false)") || !strings.Contains(pJS, "prevAudioTrack()") {
		t.Fatalf("player.js n/p shortcuts must call nextAudioTrack(false)/prevAudioTrack()")
	}
	for _, asset := range []string{"/static/modals_tags.js", "/static/modals_match.js", "/static/modals_context.js"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, asset, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", asset, rec.Code)
		}
		body := rec.Body.String()
		if asset == "/static/modals_context.js" && strings.Contains(body, `e.key === "Tab"`) {
			t.Fatalf("modals_context.js must not duplicate OverlayManager Tab focus trap")
		}
		if (asset == "/static/modals_tags.js" || asset == "/static/modals_match.js") && !strings.Contains(body, "OverlayManager.openModal") {
			t.Fatalf("%s must use OverlayManager.openModal", asset)
		}
	}

	// Verify /status/footer emits OOB #sidebar-nav, search scope toggle only marks active button, and Home renders flash toast.
	ftRec := httptest.NewRecorder()
	h.ServeHTTP(ftRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status/footer", nil))
	if ftRec.Code != http.StatusOK || !strings.Contains(ftRec.Body.String(), `id="sidebar-nav" hx-swap-oob="outerHTML"`) {
		t.Fatalf("/status/footer missing OOB #sidebar-nav: code=%d", ftRec.Code)
	}

	srRec := httptest.NewRecorder()
	h.ServeHTTP(srRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?scope=local&q=nonexistent", nil))
	if srRec.Code != http.StatusOK {
		t.Fatalf("GET /search = %d", srRec.Code)
	}
	srBody := srRec.Body.String()
	if strings.Contains(srBody, `class="btn active" href="/search?scope=unified`) {
		t.Fatalf("unified button should not be active when scope=local")
	}

	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/?msg=Library+scan+started", nil))
	if homeRec.Code != http.StatusOK || !strings.Contains(homeRec.Body.String(), "Library scan started") {
		t.Fatalf("Home missing flash toast for msg param: code=%d", homeRec.Code)
	}

	cssRec := httptest.NewRecorder()
	h.ServeHTTP(cssRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/app.css", nil))
	cssBody := cssRec.Body.String()
	if !strings.Contains(cssBody, "--dock-h") || !strings.Contains(cssBody, "max-height: 38vh") || !strings.Contains(cssBody, "var(--topbar-h, 6.5rem)") {
		t.Fatalf("app.css missing --dock-h / --topbar-h / max-height: 38vh rules")
	}
	if !strings.Contains(js, `every 3s`) || !strings.Contains(js, `target.id === "queue-rows"`) {
		t.Fatalf("core.js missing 3s queue-rows poll recovery or swap guard")
	}

	actRec := httptest.NewRecorder()
	h.ServeHTTP(actRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/activity?tab=queue&page=1", nil))
	if actRec.Code != http.StatusOK || !strings.Contains(actRec.Body.String(), "/queue/rows?") || !strings.Contains(actRec.Body.String(), "page=") || !strings.Contains(actRec.Body.String(), `hx-push-url="true"`) {
		t.Fatalf("GET /activity missing paginated /queue/rows or hx-push-url: code=%d", actRec.Code)
	}

	revRec := httptest.NewRecorder()
	h.ServeHTTP(revRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=failed", nil))
	if revRec.Code != http.StatusOK || !strings.Contains(revRec.Body.String(), "Retry Failed") {
		t.Fatalf("GET /review?tab=failed missing Retry Failed control: code=%d", revRec.Code)
	}

	fakeSrv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard([]string{t.TempDir()}, nil))
	if err != nil {
		t.Fatal(err)
	}
	retryReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/wanted/1/retry", strings.NewReader("redirect=/review?tab=failed"))
	retryReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	retryRec := httptest.NewRecorder()
	fakeSrv.Handler().ServeHTTP(retryRec, retryReq)
	if retryRec.Code != http.StatusSeeOther || !strings.HasPrefix(retryRec.Header().Get("Location"), "/review?tab=failed") {
		t.Fatalf("POST /wanted/1/retry redirect = (%d, %q, %q), want 303 to /review?tab=failed", retryRec.Code, retryRec.Header().Get("Location"), retryRec.Body.String())
	}

	batchReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/tracks/batch", strings.NewReader("action=edit_tags&track_ids=1&title=X"))
	batchReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	batchRec := httptest.NewRecorder()
	h.ServeHTTP(batchRec, batchReq)
	if batchRec.Code != http.StatusConflict {
		t.Fatalf("POST /tracks/batch action=edit_tags on non-writable roots = %d, want 409", batchRec.Code)
	}

	statsRec := httptest.NewRecorder()
	h.ServeHTTP(statsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stats", nil))
	if statsRec.Code != http.StatusSeeOther || statsRec.Header().Get("Location") != "/library?tab=overview" {
		t.Fatalf("GET /stats expected 303 -> /library?tab=overview: code=%d loc=%q", statsRec.Code, statsRec.Header().Get("Location"))
	}

	libTrackRec := httptest.NewRecorder()
	h.ServeHTTP(libTrackRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks&starred=1", nil))
	if libTrackRec.Code != http.StatusOK || !strings.Contains(libTrackRec.Body.String(), `hx-select-oob="#library-active-filters"`) {
		t.Fatalf("GET /library?tab=tracks missing hx-select-oob=#library-active-filters: code=%d", libTrackRec.Code)
	}

	dupPageRec := httptest.NewRecorder()
	h.ServeHTTP(dupPageRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=cleanup", nil))
	dupPageBody := dupPageRec.Body.String()
	if dupPageRec.Code != http.StatusOK || strings.Contains(dupPageBody, `class="btn active" href="/review?tab=cleanup&duptab=cross"`) || !strings.Contains(dupPageBody, `data-confirm="Delete selected duplicate files? (Staged for undo in the Audit Log)"`) {
		t.Fatalf("GET /review?tab=cleanup missing active toggle fix or bulk delete confirm: code=%d", dupPageRec.Code)
	}
	if !strings.Contains(js, `const wiredAttr = "data-bulk-wired-" + itemCls`) || !strings.Contains(js, `!lastChecked.isConnected`) {
		t.Fatalf("core.js missing per-itemCls wireBulk guard or disconnected anchor reset")
	}
	if !strings.Contains(libTrackRec.Body.String(), "Select Visible") || !strings.Contains(libTrackRec.Body.String(), `id="replace-album-auto-query"`) || !strings.Contains(libTrackRec.Body.String(), `hx-disabled-elt="this"`) {
		t.Fatalf("layout missing Select Visible, replace-album-auto-query, or hx-disabled-elt")
	}
	if !strings.Contains(cssRec.Body.String(), "table.activity-mbz-table td .badge-err { white-space: normal;") {
		t.Fatalf("app.css missing wrapping rule for activity-mbz-table error badges")
	}
	if strings.Count(pJS, `addEventListener("waiting"`) != 1 || !strings.Contains(pJS, "Audio preview failed to load.") {
		t.Fatalf("player.js waiting listener or error recovery check failed")
	}
	mtRec := httptest.NewRecorder()
	h.ServeHTTP(mtRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_tags.js", nil))
	if !strings.Contains(mtRec.Body.String(), "revokeCoverPreviewObjURL") || !strings.Contains(mtRec.Body.String(), "editTrackSeq") {
		t.Fatalf("modals_tags.js missing revokeCoverPreviewObjURL or editTrackSeq")
	}

	// Section 8: logs SSE/export/ProblemsTotal, fs_browse writable+symlinks, downloaders secrets not in DOM, backup restore confirm.
	logsRec := httptest.NewRecorder()
	h.ServeHTTP(logsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs?level=WARN&q=timeout", nil))
	logsBody := logsRec.Body.String()
	if logsRec.Code != http.StatusOK || !strings.Contains(logsBody, `href="/logs/export?level=WARN`) || !strings.Contains(logsBody, `q=timeout"`) || !strings.Contains(logsBody, `document.getElementById("log-rows")`) {
		t.Fatalf("/logs missing filtered export link or dynamic #log-rows lookup: code=%d", logsRec.Code)
	}

	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	dlBody := dlRec.Body.String()
	if dlRec.Code != http.StatusOK || strings.Contains(dlBody, `id="dl-h-slskd-key"`) || strings.Contains(dlBody, `id="dl-h-acoustid-key"`) {
		t.Fatalf("/settings?tab=downloaders must not round-trip secrets in hidden inputs")
	}

	bkRec := httptest.NewRecorder()
	h.ServeHTTP(bkRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=backup", nil))
	if bkRec.Code != http.StatusOK || !strings.Contains(bkRec.Body.String(), `.json,.gz,application/gzip`) || !strings.Contains(bkRec.Body.String(), `Restore this backup and overwrite`) {
		t.Fatalf("/settings?tab=backup missing gzip accept or restore confirm")
	}

	hlRec := httptest.NewRecorder()
	h.ServeHTTP(hlRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=corrupt", nil))
	if hlRec.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health = %d", hlRec.Code)
	}

	fsRoot := t.TempDir()
	realSub := filepath.Join(fsRoot, "real_dir")
	linkSub := filepath.Join(fsRoot, "sym_dir")
	if err := os.MkdirAll(realSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realSub, linkSub); err != nil {
		t.Fatal(err)
	}
	fsGuard := tagger.NewPathGuard([]string{fsRoot}, nil)
	fsSB := NewStoreBackend(context.Background(), nil, nil, nil, fsGuard)
	fsSB.SetDirectoryConfig(DirectoryConfig{MusicRoot: fsRoot, StagingRoot: t.TempDir()})
	fsSrv, err := NewServer(fsSB, fsGuard)
	if err != nil {
		t.Fatal(err)
	}
	fsRec := httptest.NewRecorder()
	fsSrv.Handler().ServeHTTP(fsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(fsRoot), nil))
	if fsRec.Code != http.StatusOK || !strings.Contains(fsRec.Body.String(), `"writable":true`) || !strings.Contains(fsRec.Body.String(), `"real_dir"`) {
		t.Fatalf("/api/fs/browse missing writable:true or real_dir: code=%d body=%s", fsRec.Code, fsRec.Body.String())
	}

	if strings.Contains(mtRec.Body.String(), `rel="noopener"`) {
		t.Fatalf("modals_tags.js must use rel=\"noopener noreferrer\" on external links")
	}
	mmRec := httptest.NewRecorder()
	h.ServeHTTP(mmRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_match.js", nil))
	if strings.Contains(mmRec.Body.String(), "#1c1917") || strings.Contains(mmRec.Body.String(), "#854d0e") {
		t.Fatalf("modals_match.js must not contain hardcoded dark-mode hex colors")
	}

	// 2. library.html and duplicates.html wrap messages/errors in .flash-toast.
	libRec := httptest.NewRecorder()
	h.ServeHTTP(libRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?msg=Saved+OK&err=Sync+Failed", nil))
	if libRec.Code != http.StatusOK {
		t.Fatalf("GET /library status = %d", libRec.Code)
	}
	libBody := libRec.Body.String()
	if !strings.Contains(libBody, `class="flash-toast"`) || !strings.Contains(libBody, `class="flash-toast flash-toast-err"`) {
		t.Fatalf("library.html missing .flash-toast / .flash-toast-err wrappers")
	}
	if !strings.Contains(libBody, `hx-post="/library/sync-starred"`) {
		t.Fatalf("library.html missing HTMX Sync Starred form")
	}

	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=cleanup&msg=Cleaned&err=Failed", nil))
	if dupRec.Code != http.StatusOK {
		t.Fatalf("GET /review?tab=cleanup status = %d", dupRec.Code)
	}
	dupBody := dupRec.Body.String()
	if !strings.Contains(dupBody, `class="flash-toast"`) || !strings.Contains(dupBody, `class="flash-toast flash-toast-err"`) {
		t.Fatalf("duplicates.html missing .flash-toast / .flash-toast-err wrappers")
	}
}

func TestSlskdThrottleReminderCookieAndDisabled(t *testing.T) {
	_, h := newUXTestServer(t)

	// Enabled & no cookie -> shown.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if !strings.Contains(rec1.Body.String(), `id="slskd-throttle-reminder"`) {
		t.Fatalf("expected slskd-throttle-reminder when slskd is enabled and cookie unset")
	}

	// Cookie dismissed -> hidden server-side.
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil)
	req2.AddCookie(&http.Cookie{Name: cookieSlskdThrottleDismiss, Value: "1"})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if strings.Contains(rec2.Body.String(), `id="slskd-throttle-reminder"`) {
		t.Fatalf("expected slskd-throttle-reminder hidden when dismissed cookie is set")
	}

	// Disabled slskd -> hidden even without cookie.
	form := url.Values{
		"section":             {"controls"},
		"has_source_controls": {"1"},
		"src_ytdlp":           {"1"},
		"downloader_priority": {"ytdlp,slskd"},
	}
	disReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/downloaders", strings.NewReader(form.Encode()))
	disReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(httptest.NewRecorder(), disReq)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if strings.Contains(rec3.Body.String(), `id="slskd-throttle-reminder"`) {
		t.Fatalf("expected slskd-throttle-reminder hidden when slskd is disabled")
	}
}

func TestCookiePreferencesPersistence(t *testing.T) {
	_, h := newUXTestServer(t)

	// 1. /library sets md_library_prefs and restores from cookie on bare GET /library.
	recLib1 := httptest.NewRecorder()
	h.ServeHTTP(recLib1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks&sort=album&dir=desc", nil))
	if recLib1.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=tracks status = %d", recLib1.Code)
	}
	var libCookie *http.Cookie
	for _, c := range recLib1.Result().Cookies() {
		if c.Name == cookieLibraryPrefs {
			libCookie = c
			break
		}
	}
	if libCookie == nil {
		t.Fatalf("expected %s cookie to be set", cookieLibraryPrefs)
	}
	reqLib2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil)
	reqLib2.AddCookie(libCookie)
	recLib2 := httptest.NewRecorder()
	h.ServeHTTP(recLib2, reqLib2)
	if !strings.Contains(recLib2.Body.String(), `<option value="album" selected>`) {
		t.Fatalf("expected /library to restore sort=album from cookie")
	}

	// 2. /logs defaults to INFO+ and persists md_logs_prefs.
	recLogs1 := httptest.NewRecorder()
	h.ServeHTTP(recLogs1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs", nil))
	if !strings.Contains(recLogs1.Body.String(), `<option value="INFO+" selected>`) {
		t.Fatalf("expected /logs to default to INFO+")
	}
	recLogs2 := httptest.NewRecorder()
	h.ServeHTTP(recLogs2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs?level=WARN&q=retry", nil))
	var logsCookie *http.Cookie
	for _, c := range recLogs2.Result().Cookies() {
		if c.Name == cookieLogsPrefs {
			logsCookie = c
			break
		}
	}
	if logsCookie == nil {
		t.Fatalf("expected %s cookie to be set", cookieLogsPrefs)
	}
	reqLogs3 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs", nil)
	reqLogs3.AddCookie(logsCookie)
	recLogs3 := httptest.NewRecorder()
	h.ServeHTTP(recLogs3, reqLogs3)
	if !strings.Contains(recLogs3.Body.String(), `<option value="WARN" selected>`) {
		t.Fatalf("expected /logs to restore level=WARN from cookie")
	}

	// 3. /artists & /artists/calendar persist md_artists_prefs.
	recArt := httptest.NewRecorder()
	h.ServeHTTP(recArt, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists?view=grid", nil))
	var artCookie *http.Cookie
	for _, c := range recArt.Result().Cookies() {
		if c.Name == cookieArtistsPrefs {
			artCookie = c
			break
		}
	}
	if artCookie == nil {
		t.Fatalf("expected %s cookie to be set", cookieArtistsPrefs)
	}

	// 4. md_search_scope persists topbar search scope.
	reqScope := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=overview", nil)
	reqScope.AddCookie(&http.Cookie{Name: cookieSearchScope, Value: "remote"})
	recScope := httptest.NewRecorder()
	h.ServeHTTP(recScope, reqScope)
	if !strings.Contains(recScope.Body.String(), `id="global-search-scope" type="hidden" name="scope" value="remote"`) {
		t.Fatalf("expected #global-search-scope to restore value=remote from cookie")
	}
}

type errSyncStarredBackend struct {
	*StoreBackend
	syncErr error
}

func (b *errSyncStarredBackend) SyncSubsonicStarred(context.Context) (int, error) {
	if b.syncErr != nil {
		return 0, b.syncErr
	}
	return 3, nil
}

func TestSyncStarredHTMXAndFallbackError(t *testing.T) {
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: tmp, StagingRoot: tmp})
	b := &errSyncStarredBackend{StoreBackend: sb, syncErr: errors.New("OpenSubsonic URL is not configured")}
	srv, err := NewServer(b, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// HTMX error (subsonic unconfigured) returns HX-Trigger showToast with error=true.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/sync-starred", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HTMX sync-starred status = %d, want 200", rec.Code)
	}
	var trig map[string]map[string]any
	if err := json.Unmarshal([]byte(rec.Header().Get("HX-Trigger")), &trig); err != nil {
		t.Fatalf("invalid HX-Trigger JSON %q: %v", rec.Header().Get("HX-Trigger"), err)
	}
	if trig["showToast"]["error"] != true {
		t.Fatalf("expected showToast.error=true, got %+v", trig)
	}

	// Non-HTMX error redirects with ?err=.
	recFall := httptest.NewRecorder()
	h.ServeHTTP(recFall, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/sync-starred", nil))
	if recFall.Code != http.StatusSeeOther || !strings.Contains(recFall.Header().Get("Location"), "err=") {
		t.Fatalf("non-HTMX fallback = (%d, %q), want 303 with err=", recFall.Code, recFall.Header().Get("Location"))
	}
}

func TestStatsLayoutLogsSeverityTimezoneAndFooter(t *testing.T) {
	// 1. DetectLogLevel classifies DEBUG ... http 503 as DEBUG, not ERROR.
	if got := app.DetectLogLevel("DEBUG musicbrainz: GET /ws/2/artist?query=foo dur=120ms err=http 503"); got != "DEBUG" {
		t.Fatalf("DetectLogLevel = %q, want DEBUG", got)
	}

	// 2. Timezone cookie resolution and formatting.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs", nil)
	req.AddCookie(&http.Cookie{Name: cookieTimezone, Value: url.QueryEscape("America/Chicago")})
	loc := resolveRequestLocation(req)
	if loc.String() != "America/Chicago" {
		t.Fatalf("resolveRequestLocation = %q, want America/Chicago", loc.String())
	}
	utcTime := time.Date(2026, 6, 15, 18, 0, 0, 0, time.UTC)
	if got := formatTimeInCtx(withRequestLocation(context.Background(), loc), utcTime, "2006-01-02 15:04"); got != "2026-06-15 13:00" {
		t.Fatalf("formatTimeInCtx = %q, want 2026-06-15 13:00", got)
	}

	// 3. Stats layout, htmx-config, md_tz script, and GET /status/footer.
	_, h := newUXTestServer(t)

	recStats := httptest.NewRecorder()
	h.ServeHTTP(recStats, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=overview", nil))
	statsBody := recStats.Body.String()
	for _, want := range []string{`class="stats-breakdown-grid"`, `stats-genres-card`, `stats-genre-pills`, `"historyCacheSize":10`, `"refreshOnHistoryMiss":false`, `md_tz=`} {
		if !strings.Contains(statsBody, want) {
			t.Fatalf("/library?tab=overview missing %q", want)
		}
	}

	recFooter := httptest.NewRecorder()
	h.ServeHTTP(recFooter, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status/footer", nil))
	if recFooter.Code != http.StatusOK || !strings.Contains(recFooter.Body.String(), `id="status-footer"`) {
		t.Fatalf("GET /status/footer = (%d), missing #status-footer", recFooter.Code)
	}
}

func TestFetchRemoteCoverRateLimitCooldown(t *testing.T) {
	const mbid429 = "44444444-4444-4444-8444-444444444444"
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCoverBaseURL(ts.URL)

	if d, _ := sb.FetchRemoteCover(context.Background(), mbid429); len(d) != 0 {
		t.Fatalf("expected empty cover on 429")
	}
	if d, _ := sb.FetchRemoteCover(context.Background(), mbid429); len(d) != 0 {
		t.Fatalf("expected empty cover during cooldown")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit before cooldown, got %d", hits.Load())
	}
}
