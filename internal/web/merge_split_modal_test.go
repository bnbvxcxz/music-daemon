package web

import (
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

	req := httptest.NewRequest(http.MethodGet, "/library", nil)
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

	jsReq := httptest.NewRequest(http.MethodGet, "/static/modals_match.js", nil)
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
