package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSplitAndMergeModalCopyAndPreviewAssets(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="split-modal-tracks-preview"`,
		`clears their <code>release_mbid</code>`,
		`Blank keeps each track`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in rendered layout", want)
		}
	}

	jsReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_match.js", nil)
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, jsReq)
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /static/modals_match.js status=%d", jsRec.Code)
	}
	js := jsRec.Body.String()
	for _, want := range []string{
		`Result Disc`,
		`Read-only tracks skipped with Auto-renumber discs:`,
		`split-modal-tracks-preview`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("expected %q in modals_match.js", want)
		}
	}
}

func TestMergeAndArtistMatchErrorsUseErrQueryParam(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// Empty album merge -> err= query param (not msg=).
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/merge", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "err=") || strings.Contains(loc, "msg=") {
		t.Fatalf("expected merge error redirect to use err=, got %q", loc)
	}

	// Invalid artist MBID -> err= query param (not msg=).
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/local/match", strings.NewReader("current_name=Demo&artist_mbid=bad"))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	loc2 := rec2.Header().Get("Location")
	if !strings.Contains(loc2, "err=") || strings.Contains(loc2, "msg=") {
		t.Fatalf("expected artist match error redirect to use err=, got %q", loc2)
	}

	// release_detail renders .Error as flash-toast-err.
	relReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/11111111-1111-1111-1111-111111111111?err=Boom", nil)
	relRec := httptest.NewRecorder()
	h.ServeHTTP(relRec, relReq)
	if !strings.Contains(relRec.Body.String(), "flash-toast-err") || !strings.Contains(relRec.Body.String(), "Boom") {
		t.Fatalf("expected release_detail to render flash-toast-err for err= query param")
	}
}

func TestLibraryGenreClearAndArtistTogglePreserveFilters(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=albums&genre=Jazz&folder=/music/jazz&view=list", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library status=%d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `folder=%2Fmusic%2Fjazz`) || !strings.Contains(body, `view=list`) {
		t.Fatalf("expected genre clear link to preserve folder and view params")
	}

	ctxReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_context.js", nil)
	ctxRec := httptest.NewRecorder()
	h.ServeHTTP(ctxRec, ctxReq)
	if !strings.Contains(ctxRec.Body.String(), `addCtxBtn(sub, "Edit Tags", () => openEditAlbumModal`) {
		t.Fatal("expected album context menu label renamed from 'Edit Tags / Match' to 'Edit Tags'")
	}
}

func TestMatchModalPolishAndScrollPreservation(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `id="match-artist-remove-btn"`) {
		t.Fatal("expected #match-artist-remove-btn in layout")
	}
	for _, modalForm := range []string{`id="cover-modal-form"`, `id="merge-modal-form"`, `id="split-modal-form"`, `id="edit-track-form"`, `id="batch-track-form"`} {
		idx := strings.Index(body, modalForm)
		if idx < 0 {
			t.Fatalf("missing %s", modalForm)
		}
		snippet := body[idx:min(len(body), idx+160)]
		if strings.Contains(snippet, "show:window:top") {
			t.Fatalf("expected %s to preserve scroll (no show:window:top), got %s", modalForm, snippet)
		}
	}

	coreRec := httptest.NewRecorder()
	h.ServeHTTP(coreRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	coreJS := coreRec.Body.String()
	for _, want := range []string{"mdExtractMBID", "mdClearPendingMBSearch", "cancelReplaceAlbumSearch"} {
		if !strings.Contains(coreJS, want) {
			t.Fatalf("expected %q in core.js", want)
		}
	}
}

func TestArtistMergeModalIncludesLocalPickerAndPostsSources(t *testing.T) {
	sb := &smokeBackend{fakeWebBackend: &fakeWebBackend{}}
	srv, err := NewServer(sb, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=artists", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=artists status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="artist-merge-local-query"`,
		`id="artist-merge-local-results"`,
		`Add local artist to merge`,
		`Match Local Artist to MusicBrainz`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in #artist-merge-modal markup", want)
		}
	}

	jsReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_match.js", nil)
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, jsReq)
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET /static/modals_match.js status=%d", jsRec.Code)
	}
	js := jsRec.Body.String()
	for _, want := range []string{
		`appendArtistMergeSourceRow`,
		`searchLocalArtistsForMerge`,
		`/match/search?kind=local_artist&q=`,
		`artist-merge-local-query`,
	} {
		if !strings.Contains(js, want) {
			t.Fatalf("expected %q in modals_match.js", want)
		}
	}

	// GET /match/search?kind=local_artist returns JSON array (empty when no matches in fake).
	sReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=local_artist&q=demo", nil)
	sRec := httptest.NewRecorder()
	h.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK || !strings.Contains(sRec.Body.String(), `"artists"`) {
		t.Fatalf("GET /match/search?kind=local_artist status=%d body=%s", sRec.Code, sRec.Body.String())
	}

	// POST /artists/merge with submitted source_artists still posts cleanly.
	form := url.Values{
		"source_artists": {"Alias One", "Alias Two"},
		"target_name":    {"Canonical Artist"},
	}
	mReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/merge", strings.NewReader(form.Encode()))
	mReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusSeeOther || sb.mergedInto != "Canonical Artist" || len(sb.mergedSrc) != 2 {
		t.Fatalf("POST /artists/merge code=%d mergedInto=%q sources=%v", mRec.Code, sb.mergedInto, sb.mergedSrc)
	}
}

func TestReleaseDetailBackButtonTargetsCurrentArtist(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	tmpl := srv.templates["release_detail"]
	if tmpl == nil {
		t.Fatal("release_detail template missing")
	}

	render := func(d app.ReleaseDetailView) string {
		var buf strings.Builder
		data := struct {
			Detail            app.ReleaseDetailView
			Error             string
			Message           string
			RootsReadOnlyMode bool
		}{Detail: d}
		if err := tmpl.ExecuteTemplate(&buf, "content", data); err != nil {
			t.Fatalf("execute release_detail: %v", err)
		}
		return buf.String()
	}

	// 1. Remote/matched release with artist MBID links to /artists/mbz/<mbid>.
	artMBID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	matchedHTML := render(app.ReleaseDetailView{
		Release: domain.Release{
			MBID:         "11111111-1111-4111-8111-111111111111",
			Title:        "Matched Album",
			ArtistCredit: "二階堂和美",
			ArtistMBIDs:  []string{artMBID},
		},
	})
	wantMatched := `<a class="btn" href="/artists/mbz/` + artMBID + `">← 二階堂和美</a>`
	if !strings.Contains(matchedHTML, wantMatched) {
		t.Fatalf("expected back button %q for matched release", wantMatched)
	}

	// 2. Local-only release links to /artists/local?name=<artist>.
	localHTML := render(app.ReleaseDetailView{
		LocalAlbum:   true,
		FirstTrackID: 42,
		Release: domain.Release{
			Title:        "Local Album",
			ArtistCredit: "Kazumi Nikaido",
		},
	})
	wantLocal := `<a class="btn" href="/artists/local?name=Kazumi&#43;Nikaido">← Kazumi Nikaido</a>`
	if !strings.Contains(localHTML, wantLocal) {
		t.Fatalf("expected back button %q for local release", wantLocal)
	}

	// 3. Release with no artist falls back to /library?tab=albums.
	fallbackHTML := render(app.ReleaseDetailView{
		Release: domain.Release{
			MBID:  "22222222-2222-4222-8222-222222222222",
			Title: "Orphan Album",
		},
	})
	wantFallback := `<a class="btn" href="/library?tab=albums">← Albums</a>`
	if !strings.Contains(fallbackHTML, wantFallback) {
		t.Fatalf("expected fallback back button %q when artist absent", wantFallback)
	}
}

func TestMatchAlbumModalSeparatesResultsAndSkipsAutoSearch(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	tmpl := srv.templates["release_detail"]
	if tmpl == nil {
		t.Fatal("release_detail template missing")
	}
	var buf strings.Builder
	data := struct {
		Detail            app.ReleaseDetailView
		Error             string
		Message           string
		RootsReadOnlyMode bool
	}{
		Detail: app.ReleaseDetailView{
			LocalAlbum:   true,
			FirstTrackID: 7,
			Release:      domain.Release{Title: "Album", ArtistCredit: "Artist"},
		},
	}
	if err := tmpl.ExecuteTemplate(&buf, "content", data); err != nil {
		t.Fatalf("execute release_detail: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		`id="match-album-results"`,
		`id="match-album-acoustid-results"`,
		`MusicBrainz Results`,
		`AcoustID Results`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected %q in match-album-modal", want)
		}
	}
	if strings.Contains(html, "<script") {
		t.Fatal("release_detail.html must not contain inline <script> tags")
	}
	jsBytes, err := os.ReadFile("static/release_detail.js")
	if err != nil {
		t.Fatalf("read static/release_detail.js: %v", err)
	}
	js := string(jsBytes)
	idx := strings.Index(js, "function openMatchAlbumModal()")
	if idx < 0 {
		t.Fatal("openMatchAlbumModal missing in static/release_detail.js")
	}
	snippet := js[idx:min(idx+500, len(js))]
	if strings.Contains(snippet, "runMatchAlbumSearch()") {
		t.Fatalf("openMatchAlbumModal must not auto-search on open: %s", snippet)
	}
}

func TestMergeCollisionWarningDuplicateVsSplitDisc(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	jsBytes, err := os.ReadFile("static/modals_match.js")
	if err != nil {
		t.Fatalf("read static/modals_match.js: %v", err)
	}
	start := strings.Index(string(jsBytes), "function mdNormalizeTrackTitle(")
	end := strings.Index(string(jsBytes), "window.buildMergeCollisionWarningHTML = buildMergeCollisionWarningHTML;")
	if start < 0 || end < start {
		t.Fatal("could not locate merge collision helper functions in modals_match.js")
	}
	helperSrc := string(jsBytes)[start:end]

	script := `
const escHtml = (s) => String(s).replace(/&/g,"&amp;").replace(/</g,"&lt;").replace(/>/g,"&gt;").replace(/"/g,"&quot;");
` + helperSrc + `
const dupPreview = {
  albums: [
    { release_mbid: "11111111-1111-1111-1111-111111111111" },
    { release_mbid: "22222222-2222-2222-2222-222222222222" },
  ],
  collisions: Array.from({ length: 12 }, (_, i) => ({
    disc: 1,
    track: i + 1,
    titles: ["Track " + (i + 1), "  track " + (i + 1) + "  "],
  })),
};
const splitPreview = {
  albums: [
    { release_mbid: "11111111-1111-1111-1111-111111111111" },
    { release_mbid: "11111111-1111-1111-1111-111111111111" },
  ],
  collisions: [
    { disc: 1, track: 1, titles: ["Intro", "Part Two"] },
    { disc: 1, track: 2, titles: ["Song A", "Song B"] },
  ],
};
console.log(JSON.stringify({
  dup: buildMergeCollisionWarningHTML(dupPreview),
  split: buildMergeCollisionWarningHTML(splitPreview),
}));
`
	out, err := exec.CommandContext(context.Background(), nodeBin, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node execution failed: %v\n%s", err, string(out))
	}
	res := string(out)
	// Extract substrings directly with strings.Contains checks on decoded JSON fields.
	idx := strings.Index(res, `,"split":`)
	if idx < 0 {
		t.Fatalf("unexpected node output: %s", res)
	}
	dupHTML := res[:idx]
	splitHTML := res[idx:]

	// 1. 12/12 duplicate collision with different MBIDs shows duplicate guidance, never Auto-renumber discs.
	for _, want := range []string{
		"Looks like duplicate copies of the same album",
		"12/12 tracks match",
		"keep one copy instead of merging",
		"Selected folders have different Release MBIDs.",
		"12 duplicate tracks",
		"<details",
		"(duplicate)",
		"<li><code>D1-T1</code>",
	} {
		if !strings.Contains(dupHTML, want) {
			t.Fatalf("duplicate warning missing %q: %s", want, dupHTML)
		}
	}
	if strings.Contains(dupHTML, "Auto-renumber discs") {
		t.Fatalf("duplicate warning must never suggest Auto-renumber discs: %s", dupHTML)
	}
	if strings.Contains(dupHTML, " / ") || strings.Contains(dupHTML, "); D1-") {
		t.Fatalf("duplicate warning must not emit A / A semicolon dump: %s", dupHTML)
	}

	// 2. Conflicting track numbers with distinct titles still shows the split-disc hint cleanly.
	for _, want := range []string{
		"Disc/Track Collisions (2):",
		"2 conflicting track number(s)",
		"Auto-renumber discs sequentially",
		"Intro vs Part Two",
		"Song A vs Song B",
		"<details",
	} {
		if !strings.Contains(splitHTML, want) {
			t.Fatalf("split warning missing %q: %s", want, splitHTML)
		}
	}
	if strings.Contains(splitHTML, "duplicate copies") {
		t.Fatalf("split warning must not claim duplicate copies: %s", splitHTML)
	}
}
