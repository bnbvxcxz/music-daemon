package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type reviewStatsBackend struct {
	fakeWebBackend
	wanted []WantedRow
	dup    DuplicatesView
}

func (b *reviewStatsBackend) ListWanted(context.Context, string) ([]WantedRow, error) {
	return b.wanted, nil
}

func (b *reviewStatsBackend) ListQuarantine(context.Context) ([]QuarantineItem, error) {
	return nil, nil
}

func (b *reviewStatsBackend) GetDuplicatesView(context.Context) (DuplicatesView, error) {
	return b.dup, nil
}

func TestReviewFailedGrabsShowsSummaryAndColumns(t *testing.T) {
	be := &reviewStatsBackend{
		wanted: []WantedRow{
			{ID: 1, Kind: domain.WantedKindRelease, ArtistName: "A", Title: "Album 1", LastError: "no results found", FailedPeers: []string{"p1", "p2"}, UpdatedAt: "2027-01-01 12:00"},
			{ID: 2, Kind: domain.WantedKindRecording, ArtistName: "B", Title: "Track 2", LastError: "HTTP 503 temporarily busy", FailedPeers: []string{"p3"}, UpdatedAt: "2027-01-01 12:05"},
			{ID: 3, Kind: domain.WantedKindRelease, ArtistName: "C", Title: "Album 3", LastError: "request timed out", UpdatedAt: "2027-01-01 12:10"},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=failed", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<strong>3 failed</strong>",
		"Showing 3 on this page",
		"No Match: 1",
		"MB 503/429: 1",
		"Timeout: 1",
		"<th>Reason</th>",
		"<th>Attempts</th>",
		"<th>Last Attempt</th>",
		"2027-01-01 12:00",
		"<details class=\"review-err-details\">",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in /review?tab=failed HTML", want)
		}
	}
	if strings.Contains(body, "Clear Invalid") {
		t.Errorf("unexpected Clear Invalid button when InvalidCount=0")
	}
}

func TestReviewCleanupScanningShowsProgressBarAndHidesZeroCounts(t *testing.T) {
	be := &reviewStatsBackend{
		dup: DuplicatesView{
			Scanning:      true,
			ScanPhase:     "hashing",
			ScanProcessed: 42,
			ScanTotal:     100,
			ScanPercent:   42,
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=cleanup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`role="progressbar"`,
		`Scanning 42 / 100 tracks (42%)`,
		`Within-Release Duplicates (Scanning…)`,
		`Cross-Release Shared Recordings (Scanning…)`,
		`Cleanup (Duplicates &amp; Merges) (Scanning…)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in /review?tab=cleanup HTML", want)
		}
	}
	for _, forbid := range []string{
		`Within-Release Duplicates (0)`,
		`Cross-Release Shared Recordings (0)`,
	} {
		if strings.Contains(body, forbid) {
			t.Errorf("misleading %q must not appear while scanning", forbid)
		}
	}

	srec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(srec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review/cleanup/status", nil))
	if srec.Code != http.StatusOK {
		t.Fatalf("GET /review/cleanup/status status = %d", srec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(srec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload["scanning"] != true || payload["percent"] != float64(42) || payload["processed"] != float64(42) {
		t.Fatalf("unexpected cleanup status payload: %#v", payload)
	}
}

func TestReviewFailedGrabsShowsClearInvalidButton(t *testing.T) {
	be := &reviewStatsBackend{
		wanted: []WantedRow{
			{ID: 1, Kind: domain.WantedKindRelease, ArtistName: "A", Title: "Bad 1", LastError: "release_mbid or release_group_mbid required"},
			{ID: 2, Kind: domain.WantedKindReleaseGroup, ArtistName: "B", Title: "Bad 2", LastError: "release_acquire: release_mbid or release_group_mbid required"},
			{ID: 3, Kind: domain.WantedKindRelease, ArtistName: "C", Title: "Real Miss", LastError: "no matching release found on slskd"},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=failed", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Invalid MBID: 2",
		"No Match: 1",
		`action="/queue/clear-invalid"`,
		"Clear Invalid (2)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in /review?tab=failed HTML", want)
		}
	}
}
