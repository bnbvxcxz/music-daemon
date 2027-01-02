package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type releaseStateTestBackend struct {
	*fakeWebBackend
	detail        ReleaseDetailView
	queuedRelease bool
	queuedStatus  string
	queuedTracks  map[string]bool
}

func (b *releaseStateTestBackend) GetReleaseDetail(context.Context, string) (ReleaseDetailView, error) {
	return b.detail, nil
}

func (b *releaseStateTestBackend) GetReleaseGroupDetail(context.Context, string, string) (ReleaseDetailView, error) {
	return b.detail, nil
}

func (b *releaseStateTestBackend) LookupQueuedRelease(context.Context, string, string, []string) (bool, string, map[string]bool) {
	return b.queuedRelease, b.queuedStatus, b.queuedTracks
}

func TestReleasePageActionsStateSummaryAndQueuedStatus(t *testing.T) {
	relMBID := "11111111-1111-4111-8111-111111111111"
	rgMBID := "22222222-2222-4222-8222-222222222222"
	rec1 := "33333333-3333-4333-8333-333333333333"
	rec2 := "44444444-4444-4444-8444-444444444444"

	baseDetail := ReleaseDetailView{
		Release: domain.Release{
			MBID:         relMBID,
			Title:        "Test Unowned LP",
			ArtistCredit: "Test Artist",
			ReleaseDate:  "2024",
		},
		ReleaseGroupMBID:   rgMBID,
		IsReleaseGroupView: true,
		Tracks: []TrackRow{
			{TrackNumber: 1, DiscNumber: 1, Title: "Track One", ArtistCredit: "Test Artist", RecordingMBID: rec1, DurationMS: 1_200_000, Owned: false},
			{TrackNumber: 2, DiscNumber: 1, Title: "Track Two", ArtistCredit: "Test Artist", RecordingMBID: rec2, DurationMS: 1_301_000, Owned: false},
		},
	}

	t.Run("unowned release promotes grab and manual slskd search and hides local-only menu items", func(t *testing.T) {
		be := &releaseStateTestBackend{fakeWebBackend: &fakeWebBackend{}, detail: baseDetail}
		srv, err := NewServer(be, nil)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/release-groups/mbz/"+rgMBID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := rec.Body.String()
		menuIdx := strings.Index(body, `aria-label="More album actions"`)
		if menuIdx <= 0 {
			t.Fatalf("missing overflow menu on release page")
		}
		primaryBar := body[:menuIdx]
		menuPart := body[menuIdx:]
		if endIdx := strings.Index(menuPart, "</details>"); endIdx > 0 {
			menuPart = menuPart[:endIdx]
		}

		if !strings.Contains(primaryBar, "Add to Library / Grab Release") {
			t.Fatalf("expected Add to Library / Grab Release in primary action bar")
		}
		if !strings.Contains(primaryBar, "Manual Search (slskd)") {
			t.Fatalf("expected Manual Search (slskd) in primary action bar")
		}
		if !strings.Contains(body, `0 / 2 tracks owned · 2 missing · 41:41`) {
			t.Fatalf("expected compact track ownership/runtime summary line")
		}
		if !strings.Contains(body, `data-copy-mbid="`+relMBID+`"`) {
			t.Fatalf("expected click-to-copy MBID button")
		}
		if strings.Contains(primaryBar, `data-ui-action="edit-album-modal"`) || strings.Contains(primaryBar, `data-ui-action="cover-modal"`) {
			t.Fatalf("expected Edit Album and Change Artwork demoted into overflow menu when 0 tracks owned")
		}
		if !strings.Contains(menuPart, "No local tracks owned yet") {
			t.Fatalf("expected demoted Edit Album / Change Artwork to explain why disabled")
		}
		for _, localOnly := range []string{"Export M3U", "Backfill Lyrics", "/unmatch"} {
			if strings.Contains(menuPart, localOnly) {
				t.Fatalf("expected local-only item %q hidden when 0 tracks owned", localOnly)
			}
		}
	})

	t.Run("queued release shows queued badge link and disabled grab reason", func(t *testing.T) {
		be := &releaseStateTestBackend{
			fakeWebBackend: &fakeWebBackend{},
			detail:         baseDetail,
			queuedRelease:  true,
			queuedStatus:   "searching",
		}
		srv, err := NewServer(be, nil)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relMBID, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `href="/activity?tab=queue"`) || !strings.Contains(body, "Queued (searching)") {
			t.Fatalf("expected visible Queued badge linking to /activity?tab=queue")
		}
		if !strings.Contains(body, `disabled title="Already queued for download — view progress in Activity Queue">Queued</button>`) {
			t.Fatalf("expected disabled per-track Grab button with Queued label and tooltip reason")
		}
	})
}
