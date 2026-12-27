package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
