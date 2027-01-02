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

func TestSidebarBadgesAndNeedsAttention(t *testing.T) {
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

func TestBuildNavSectionsQueueBadgeUsesPendingJobs(t *testing.T) {
	t.Parallel()
	sections := BuildNavSections(FooterStatus{
		PendingJobs:   191,
		FailedWanted:  5393,
		QuarantineCnt: 2,
		ReviewCnt:     5395,
	})
	for _, sec := range sections {
		for _, item := range sec.Items {
			if item.Key == "queue" {
				if item.Badge != 191 || item.BadgeKind != "" {
					t.Fatalf("queue nav badge = (%d, %q), want (191, \"\")", item.Badge, item.BadgeKind)
				}
				return
			}
		}
	}
	t.Fatal("missing queue nav item")
}

func TestFooterStatusPreservesActiveSidebarNav(t *testing.T) {
	t.Parallel()
	b := &stubChunk7Backend{fakeWebBackend: &fakeWebBackend{}}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/status/footer", nil)
	req.Header.Set("HX-Current-URL", "http://localhost:8080/activity?tab=queue")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /status/footer, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/activity" class="active"`) {
		t.Fatalf("expected OOB sidebar to keep active class on /activity, got:\n%s", body)
	}
	if !strings.Contains(body, `>Monitored<`) || !strings.Contains(body, `>Activity<`) {
		t.Fatalf("expected Monitored and Activity sidebar labels, got:\n%s", body)
	}
}

func TestBuildNavSectionsImportBadgePrecedence(t *testing.T) {
	t.Parallel()
	findNav := func(footer FooterStatus, key string) NavItem {
		for _, sec := range BuildNavSections(footer) {
			for _, item := range sec.Items {
				if item.Key == key {
					return item
				}
			}
		}
		t.Fatalf("missing nav item %q", key)
		return NavItem{}
	}

	cases := []struct {
		name     string
		footer   FooterStatus
		wantCnt  int
		wantKind string
	}{
		{
			name:     "hidden when zero",
			footer:   FooterStatus{},
			wantCnt:  0,
			wantKind: "",
		},
		{
			name:     "neutral when only active",
			footer:   FooterStatus{ImportActiveCnt: 3},
			wantCnt:  3,
			wantKind: "",
		},
		{
			name:     "warn beats neutral",
			footer:   FooterStatus{ImportWarnCnt: 2, ImportActiveCnt: 3},
			wantCnt:  2,
			wantKind: "warn",
		},
		{
			name:     "err beats warn and neutral",
			footer:   FooterStatus{ImportErrCnt: 1, ImportWarnCnt: 2, ImportActiveCnt: 3},
			wantCnt:  1,
			wantKind: "err",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := findNav(tc.footer, "import")
			if got.Badge != tc.wantCnt || got.BadgeKind != tc.wantKind {
				t.Fatalf("import badge = (%d, %q), want (%d, %q)", got.Badge, got.BadgeKind, tc.wantCnt, tc.wantKind)
			}
		})
	}

	// Ensure /review stays strictly for Failed Grabs + Quarantine and does not count import sessions.
	rev := findNav(FooterStatus{ReviewCnt: 2, QuarantineCnt: 1, ImportErrCnt: 4, ImportWarnCnt: 5, ImportActiveCnt: 6}, "review")
	if rev.Badge != 3 || rev.BadgeKind != "warn" {
		t.Fatalf("review badge = (%d, %q), want (3, \"warn\")", rev.Badge, rev.BadgeKind)
	}
}
