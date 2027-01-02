package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type queuePolishBackend struct {
	fakeWebBackend
	wanted []WantedRow
}

func (b *queuePolishBackend) GetActivity(context.Context, string, string) (ActivityView, error) {
	return ActivityView{Tab: "queue", Items: b.wanted}, nil
}

func TestActivityQueuePolish(t *testing.T) {
	const (
		relMBID = "11111111-2222-3333-4444-555555555555"
		rgMBID  = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		recMBID = "99999999-8888-7777-6666-555555555555"
	)

	// 1. MBID extraction fallback from primary field and LastError.
	cases := []struct {
		name     string
		row      WantedRow
		wantKind string
		wantMBID string
	}{
		{
			name: "release falls back to ReleaseGroupMBID",
			row: WantedRow{
				Kind:             domain.WantedKindRelease,
				ReleaseGroupMBID: rgMBID,
			},
			wantKind: "release_group",
			wantMBID: rgMBID,
		},
		{
			name: "extract release-group MBID from error URL",
			row: WantedRow{
				Kind:      domain.WantedKindReleaseGroup,
				LastError: "musicbrainz /ws/2/release-group/" + rgMBID + " returned HTTP 503: Service Unavailable",
			},
			wantKind: "release_group",
			wantMBID: rgMBID,
		},
		{
			name: "extract release MBID from error JSON payload",
			row: WantedRow{
				Kind:      domain.WantedKindRelease,
				LastError: `{"error":"503 Service Unavailable","release_mbid":"` + relMBID + `"}`,
			},
			wantKind: "release",
			wantMBID: relMBID,
		},
		{
			name: "extract recording MBID from error",
			row: WantedRow{
				Kind:      domain.WantedKindRecording,
				LastError: "fetch https://musicbrainz.org/ws/2/recording/" + recMBID + ": 503",
			},
			wantKind: "recording",
			wantMBID: recMBID,
		},
	}
	for _, tc := range cases {
		if got := tc.row.ActiveMBIDKind(); got != tc.wantKind {
			t.Errorf("%s: ActiveMBIDKind() = %q, want %q", tc.name, got, tc.wantKind)
		}
		if got := tc.row.ActiveMBID(); got != tc.wantMBID {
			t.Errorf("%s: ActiveMBID() = %q, want %q", tc.name, got, tc.wantMBID)
		}
	}

	// 2. Concise 503 error summary deduplication.
	raw503 := `musicbrainz /ws/2/release/` + relMBID + ` returned HTTP 503: Service Unavailable {"error":"temporarily busy"}`
	summary503 := formatReadableError(raw503)
	if summary503 != "MusicBrainz unavailable (HTTP 503) — retrying" {
		t.Fatalf("unexpected 503 summary: %q", summary503)
	}
	if got := formatReadableError(`Post "http://slskd:5030/api/v0/searches": context deadline exceeded (Client.Timeout)`); got != "Transfer or search timed out" {
		t.Fatalf("port 5030 must not match HTTP 503, got %q", got)
	}

	// 3. Rendered /queue/rows HTML check.
	qb := &queuePolishBackend{
		wanted: []WantedRow{
			{
				ID:         42,
				Kind:       domain.WantedKindRelease,
				ArtistName: "Test Artist",
				Title:      "Test Album",
				Status:     domain.WantedStatusFailed,
				LastError:  raw503,
			},
			{
				ID:         43,
				Kind:       domain.WantedKindReleaseGroup,
				ArtistName: "Other Artist",
				Title:      "Other Album",
				Status:     domain.WantedStatusFailed,
				LastError:  "short error",
			},
		},
	}
	srv, err := NewServer(qb, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/queue/rows", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /queue/rows status = %d", rec.Code)
	}
	body := rec.Body.String()
	// Unclipped MBID cell & code class present.
	if !strings.Contains(body, `class="queue-mbid-cell"`) || !strings.Contains(body, `class="queue-mbid-code"`) {
		t.Fatalf("expected queue-mbid-cell and queue-mbid-code in /queue/rows output:\n%s", body)
	}
	// Extracted MBID populated in MBID & Links cell even when ReleaseMBID field was empty.
	if !strings.Contains(body, relMBID) || !strings.Contains(body, "https://musicbrainz.org/release/"+relMBID) {
		t.Fatalf("expected extracted release MBID link in /queue/rows output:\n%s", body)
	}
	// Summary shown once in <summary>; raw message tucked in .queue-reason-detail (not printed twice in summary).
	if got := strings.Count(body, summary503); got != 1 {
		t.Fatalf("expected concise 503 summary once, got %d in:\n%s", got, body)
	}
	if !strings.Contains(body, `class="queue-reason-detail muted"`) {
		t.Fatalf("expected expandable queue-reason-detail for verbose 503 error")
	}
	// When summary == raw, no redundant <details> wrapper.
	if !strings.Contains(body, `class="badge-err queue-reason-summary queue-reason-single"`) {
		t.Fatalf("expected single-line div without duplicate <details> when summary equals raw error:\n%s", body)
	}

	// 4. CSS check for unclipped MBID code element.
	cssBytes, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(cssBytes)
	if !strings.Contains(css, "code.queue-mbid-code") || !strings.Contains(css, "overflow: visible") || !strings.Contains(css, "line-height: 1.4") {
		t.Fatalf("expected unclipped code.queue-mbid-code rule in app.css")
	}
	if !strings.Contains(css, "-webkit-line-clamp: 1") {
		t.Fatalf("expected single-line summary clamp in app.css")
	}
}
