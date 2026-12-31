package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type mbErrSearchBackend struct {
	fakeWebBackend
	searchErr error
	view      SearchView
}

func (b *mbErrSearchBackend) SearchMatchCandidates(context.Context, string, string) ([]domain.Release, []mb.RecordingSearchHit, error) {
	return nil, nil, b.searchErr
}

func (b *mbErrSearchBackend) GetSearch(context.Context, string) (SearchView, error) {
	return b.view, b.searchErr
}

func TestMatchSearchFormatsMB503WithoutRawJSONOrEntities(t *testing.T) {
	rawJSON := `{"error":"Your requests are exceeding the allowable rate limit."}`
	cases := []struct {
		name     string
		err      error
		wantText string
	}{
		{
			name:     "503 JSON body",
			err:      &mb.APIError{StatusCode: http.StatusServiceUnavailable, Endpoint: "/release", Body: rawJSON},
			wantText: "MusicBrainz is temporarily busy (HTTP 503)",
		},
		{
			name:     "429 JSON body",
			err:      &mb.APIError{StatusCode: http.StatusTooManyRequests, Endpoint: "/release", Body: rawJSON},
			wantText: "MusicBrainz rate limit reached (HTTP 429)",
		},
		{
			name:     "circuit breaker open",
			err:      mb.ErrUpstreamPaused,
			wantText: "MusicBrainz is temporarily paused",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be := &mbErrSearchBackend{searchErr: tc.err}
			srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			h := srv.Handler()

			// HTML fallback endpoint used by search.js.
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=release&q=test", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("GET /match/search code=%d, want 503", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantText) {
				t.Fatalf("expected %q in response body %q", tc.wantText, body)
			}
			if strings.Contains(body, "&#34;") || strings.Contains(body, `{"error"`) || strings.Contains(body, "exceeding the allowable") {
				t.Fatalf("raw JSON or &#34; leaked in /match/search body: %q", body)
			}

			// Artist JSON endpoint.
			arec := httptest.NewRecorder()
			h.ServeHTTP(arec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=artist&q=test", nil))
			if arec.Code != http.StatusServiceUnavailable {
				t.Fatalf("GET /match/search?kind=artist code=%d, want 503", arec.Code)
			}
			abody := arec.Body.String()
			if !strings.Contains(abody, tc.wantText) {
				t.Fatalf("expected %q in artist response body %q", tc.wantText, abody)
			}
			if strings.Contains(abody, "&#34;") || strings.Contains(abody, "exceeding the allowable") {
				t.Fatalf("raw JSON or &#34; leaked in artist search body: %q", abody)
			}
		})
	}
}
