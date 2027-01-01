package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type dismissedFilterBackend struct {
	fakeWebBackend
	lastLibraryQuery LibraryQuery
	lastHealthTab    string
	tracks           []LibraryTrackRow
}

func (b *dismissedFilterBackend) GetLibrary(_ context.Context, q LibraryQuery) (LibraryView, error) {
	b.lastLibraryQuery = q
	var rows []LibraryTrackRow
	for _, tr := range b.tracks {
		if q.Dismissed {
			if tr.IgnoreMBMatching {
				rows = append(rows, tr)
			}
			continue
		}
		if !tr.IgnoreMBMatching {
			rows = append(rows, tr)
		}
	}
	return LibraryView{
		Query:      q,
		Tracks:     rows,
		TrackCount: len(rows),
	}, nil
}

func (b *dismissedFilterBackend) GetLibraryHealth(_ context.Context, tab string, _, _ int) (LibraryHealthView, error) {
	b.lastHealthTab = tab
	return LibraryHealthView{
		MissingMBIDs:      b.tracks,
		MissingMBIDsTotal: 1,
	}, nil
}

func TestDismissedItemsHiddenByDefaultAndShownWhenFiltered(t *testing.T) {
	be := &dismissedFilterBackend{
		tracks: []LibraryTrackRow{
			{ID: 1, Title: "Visible Track", ArtistCredit: "Artist A", AlbumTitle: "Album A", IgnoreMBMatching: false},
			{ID: 2, Title: "Dismissed Track", ArtistCredit: "Artist B", AlbumTitle: "Album B", IgnoreMBMatching: true},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Health: default hides dismissed.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_mbids&view=tracks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET health default code=%d", rec.Code)
	}
	if be.lastHealthTab != "missing_mbids" {
		t.Fatalf("lastHealthTab=%q, want missing_mbids", be.lastHealthTab)
	}
	if !strings.Contains(rec.Body.String(), "Visible Track") || strings.Contains(rec.Body.String(), "Dismissed Track") {
		t.Fatalf("health default view should show only Visible Track and hide Dismissed Track")
	}

	// Health: dismissed=1 shows dismissed.
	recD := httptest.NewRecorder()
	h.ServeHTTP(recD, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=missing_mbids&view=tracks&dismissed=1", nil))
	if recD.Code != http.StatusOK {
		t.Fatalf("GET health dismissed code=%d", recD.Code)
	}
	if be.lastHealthTab != "missing_mbids_dismissed" {
		t.Fatalf("lastHealthTab=%q, want missing_mbids_dismissed", be.lastHealthTab)
	}
	if !strings.Contains(recD.Body.String(), "Dismissed Track") || strings.Contains(recD.Body.String(), "Visible Track") {
		t.Fatalf("health dismissed=1 view should show only Dismissed Track")
	}

	// Library: default hides dismissed.
	libRec := httptest.NewRecorder()
	h.ServeHTTP(libRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks", nil))
	if libRec.Code != http.StatusOK {
		t.Fatalf("GET library default code=%d", libRec.Code)
	}
	if be.lastLibraryQuery.Dismissed {
		t.Fatalf("expected LibraryQuery.Dismissed=false by default")
	}
	if !strings.Contains(libRec.Body.String(), "Visible Track") || strings.Contains(libRec.Body.String(), "Dismissed Track") {
		t.Fatalf("library default view should show only Visible Track and hide Dismissed Track")
	}

	// Library: dismissed=1 shows dismissed.
	libRecD := httptest.NewRecorder()
	h.ServeHTTP(libRecD, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks&dismissed=1", nil))
	if libRecD.Code != http.StatusOK {
		t.Fatalf("GET library dismissed code=%d", libRecD.Code)
	}
	if !be.lastLibraryQuery.Dismissed {
		t.Fatalf("expected LibraryQuery.Dismissed=true when dismissed=1")
	}
	if !strings.Contains(libRecD.Body.String(), "Dismissed Track") || strings.Contains(libRecD.Body.String(), "Visible Track") {
		t.Fatalf("library dismissed=1 view should show only Dismissed Track")
	}
}
