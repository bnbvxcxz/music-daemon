package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type collabArtistSearchBackend struct {
	fakeWebBackend
	views      map[string]SearchView
	candidates map[string][]app.MBArtistSearchHit
	searchErr  error
}

func (b *collabArtistSearchBackend) GetSearch(_ context.Context, q string) (SearchView, error) {
	if b.searchErr != nil {
		return SearchView{}, b.searchErr
	}
	if v, ok := b.views[q]; ok {
		return v, nil
	}
	return SearchView{Status: "ready"}, nil
}

func (b *collabArtistSearchBackend) SearchArtistCandidates(_ context.Context, q string, _ int) ([]app.MBArtistSearchHit, error) {
	if b.searchErr != nil {
		return nil, b.searchErr
	}
	return b.candidates[q], nil
}

func TestMatchArtistCollabFallbackGroupsConstituents(t *testing.T) {
	be := &collabArtistSearchBackend{
		views: map[string]SearchView{
			"Freddie Gibbs & Madlib": {Status: "ready"},
		},
		candidates: map[string][]app.MBArtistSearchHit{
			"Freddie Gibbs": {{MBID: "11111111-1111-4111-8111-111111111111", Name: "Freddie Gibbs", Type: "Person", Score: 100}},
			"Madlib":        {{MBID: "22222222-2222-4222-8222-222222222222", Name: "Madlib", Type: "Person", Score: 100}},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=artist&q=Freddie+Gibbs+%26+Madlib", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status     string                 `json:"status"`
		SplitTerms []string               `json:"split_terms"`
		Groups     []artistMatchGroup     `json:"groups"`
		Artists    []artistMatchCandidate `json:"artists"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(payload.SplitTerms) != 2 || payload.SplitTerms[0] != "Freddie Gibbs" || payload.SplitTerms[1] != "Madlib" {
		t.Fatalf("split_terms = %#v, want [Freddie Gibbs Madlib]", payload.SplitTerms)
	}
	if len(payload.Groups) != 2 || payload.Groups[0].Term != "Freddie Gibbs" || payload.Groups[1].Term != "Madlib" {
		t.Fatalf("groups = %#v, want Freddie Gibbs and Madlib groups", payload.Groups)
	}
	if len(payload.Artists) != 2 {
		t.Fatalf("artists count = %d, want 2", len(payload.Artists))
	}
}

func TestMatchArtistExactDuoReturnedDirectly(t *testing.T) {
	be := &collabArtistSearchBackend{
		views: map[string]SearchView{
			"Simon & Garfunkel": {
				Status: "ready",
				Result: app.MBCatalogSearchResult{
					Query: "Simon & Garfunkel",
					Artists: []app.MBArtistSearchHit{
						{MBID: "5d02f264-e225-41ff-81b8-20e741f77492", Name: "Simon & Garfunkel", Type: "Group", Score: 100},
					},
				},
			},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=artist&q=Simon+%26+Garfunkel", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		SplitTerms  []string               `json:"split_terms"`
		Unambiguous bool                   `json:"unambiguous"`
		Artists     []artistMatchCandidate `json:"artists"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(payload.SplitTerms) != 0 {
		t.Fatalf("expected no split_terms for exact duo hit, got %#v", payload.SplitTerms)
	}
	if !payload.Unambiguous || len(payload.Artists) != 1 || payload.Artists[0].Name != "Simon & Garfunkel" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
}

func TestMatchArtistTransient503ReturnsError(t *testing.T) {
	be := &collabArtistSearchBackend{
		searchErr: &mb.APIError{StatusCode: http.StatusServiceUnavailable, Endpoint: "/artist", Body: `{"error":"busy"}`},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=artist&q=Freddie+Gibbs+%26+Madlib", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "503") {
		t.Fatalf("expected retryable 503 message, got %q", rec.Body.String())
	}
}
