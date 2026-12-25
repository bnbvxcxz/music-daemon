package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubChunk8Backend struct {
	*fakeWebBackend
	nopExtendedServices
	lastQuery   LibraryQuery
	starredCnt  int
	calendar    []ReleaseCalendarItem
	importLists []ImportListRow
	syncedID    int64
}

func (s *stubChunk8Backend) PruneDisallowedWanted(context.Context) (int, error) { return 0, nil }
func (s *stubChunk8Backend) ResetLegacyCustomArtistsToDefault(context.Context, bool) (int, error) {
	return 0, nil
}

func (s *stubChunk8Backend) GetLibrary(_ context.Context, q LibraryQuery) (LibraryView, error) {
	s.lastQuery = q
	return LibraryView{Query: q}, nil
}

func (s *stubChunk8Backend) SyncSubsonicStarred(_ context.Context) (int, error) {
	return s.starredCnt, nil
}

func (s *stubChunk8Backend) GetReleaseCalendar(context.Context) ([]ReleaseCalendarItem, error) {
	return s.calendar, nil
}

func (s *stubChunk8Backend) ListImportLists(_ context.Context) ([]ImportListRow, error) {
	return s.importLists, nil
}

func (s *stubChunk8Backend) AddImportList(_ context.Context, name, kind, source string) error {
	s.importLists = append(s.importLists, ImportListRow{
		ID:      int64(len(s.importLists) + 1),
		Name:    name,
		Kind:    kind,
		Source:  source,
		Enabled: true,
	})
	return nil
}

func (s *stubChunk8Backend) DeleteImportList(_ context.Context, id int64) error {
	var kept []ImportListRow
	for _, r := range s.importLists {
		if r.ID != id {
			kept = append(kept, r)
		}
	}
	s.importLists = kept
	return nil
}

func (s *stubChunk8Backend) RootsWritableStatus(_ context.Context) (bool, string) { return true, "" }

func (s *stubChunk8Backend) SyncImportListNow(_ context.Context, id int64) (int, error) {
	s.syncedID = id
	return 3, nil
}

func TestStarredCalendarAndImportLists(t *testing.T) {
	rw := t.TempDir()
	guard := tagger.NewPathGuard([]string{rw}, nil)
	b := &stubChunk8Backend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		starredCnt:     4,
		calendar: []ReleaseCalendarItem{
			{
				ReleaseGroupMBID: "11111111-1111-1111-1111-111111111111",
				Title:            "Future Release",
				ArtistMBID:       "22222222-2222-2222-2222-222222222222",
				ArtistName:       "Boris",
				PrimaryType:      "Album",
				FirstReleaseDate: "2026-05-01",
				Owned:            false,
			},
		},
	}

	srv, err := NewServer(b, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// Library starred filters
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks&starred=1&starred_cutoff=1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library status=%d", rec.Code)
	}
	if !b.lastQuery.Starred || !b.lastQuery.StarredCutoff {
		t.Fatalf("expected Starred and StarredCutoff parsed, got %+v", b.lastQuery)
	}

	// Sync starred
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/sync-starred", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "Synced+4+starred+tracks") {
		t.Fatalf("POST /library/sync-starred status=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Discover calendar
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/calendar", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Future Release") {
		t.Fatalf("GET /artists/calendar missing release calendar: status=%d", rec.Code)
	}

	// Import list add, sync, delete
	form := url.Values{"name": {"LB"}, "kind": {"listenbrainz"}, "source": {"demo"}}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/import-lists", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(b.importLists) != 1 {
		t.Fatalf("POST /settings/import-lists status=%d lists=%d", rec.Code, len(b.importLists))
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/import-lists/1/sync", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || b.syncedID != 1 {
		t.Fatalf("POST /settings/import-lists/1/sync status=%d syncedID=%d", rec.Code, b.syncedID)
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/import-lists/1/delete", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(b.importLists) != 0 {
		t.Fatalf("POST /settings/import-lists/1/delete status=%d lists=%d", rec.Code, len(b.importLists))
	}
}
