// Package web tests for Chunk 7 sidebar badges, Needs Attention card, and modal editors.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubChunk7Backend struct {
	*fakeWebBackend
}

func (s *stubChunk7Backend) FooterStatus(_ context.Context) FooterStatus {
	return FooterStatus{FailedWanted: 2, QuarantineCnt: 3}
}

func (s *stubChunk7Backend) GetHome(ctx context.Context) (HomeView, error) {
	return HomeView{
		Footer:        s.FooterStatus(ctx),
		FailedWanted:  2,
		QuarantineCnt: 3,
	}, nil
}

func TestChunk7SidebarBadgesAndNeedsAttention(t *testing.T) {
	t.Parallel()
	b := &stubChunk7Backend{fakeWebBackend: &fakeWebBackend{}}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Needs Attention") || !strings.Contains(body, "2 Failed Download(s)") || !strings.Contains(body, "3 Quarantined Item(s)") {
		t.Fatalf("expected Needs Attention card and badges in home page")
	}
}
