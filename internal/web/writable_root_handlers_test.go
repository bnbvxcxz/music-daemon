// Package web tests for Chunk 3 track replace, track reassign, and partial missing actions.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type stubChunk3Backend struct {
	*fakeWebBackend
	nopExtendedServices
	rootsOK     bool
	grabbedMBID string
	reassignedN int
	lastTrackID int64
	lastReplace TrackReplaceInput
}

func (s *stubChunk3Backend) PruneDisallowedWanted(context.Context) (int, error) { return 0, nil }
func (s *stubChunk3Backend) ResetLegacyCustomArtistsToDefault(context.Context, bool) (int, error) {
	return 0, nil
}

func (s *stubChunk3Backend) RootsWritableStatus(_ context.Context) (bool, string) {
	if s.rootsOK {
		return true, ""
	}
	return false, "roots not writable"
}

func (s *stubChunk3Backend) GrabMissingReleaseTracks(_ context.Context, releaseMBID string) (int, error) {
	s.grabbedMBID = releaseMBID
	return 3, nil
}

func (s *stubChunk3Backend) ReplaceTrack(_ context.Context, trackID int64, in TrackReplaceInput) (string, error) {
	s.lastTrackID = trackID
	s.lastReplace = in
	return "Queued replacement", nil
}

func (s *stubChunk3Backend) ReassignReleaseTracks(_ context.Context, _ string, assignments []TrackAssignment) (int, error) {
	s.reassignedN = len(assignments)
	return len(assignments), nil
}

func TestHandlersRequireWritableRootsAndDispatch(t *testing.T) {
	t.Parallel()
	b := &stubChunk3Backend{fakeWebBackend: &fakeWebBackend{}, rootsOK: false}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Blocked when roots are not writable
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/11111111-1111-1111-1111-111111111111/grab-missing", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when roots read-only, got %d", rec.Code)
	}

	// 2. Allowed when roots are writable
	b.rootsOK = true
	srv.invalidateRootsCache()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/11111111-1111-1111-1111-111111111111/grab-missing", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d", rec.Code)
	}
	if b.grabbedMBID != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("expected grabbed MBID recorded, got %q", b.grabbedMBID)
	}

	// 3. Reassign track files
	form := url.Values{}
	form.Add("track_id", "42")
	form.Set("disc_42", "1")
	form.Set("track_42", "5")
	form.Set("slot_42", "2|3|33333333-3333-3333-3333-333333333333|44444444-4444-4444-4444-444444444444|Track Three")
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/11111111-1111-1111-1111-111111111111/reassign", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || b.reassignedN != 1 {
		t.Fatalf("expected 303 and 1 reassigned track, got code=%d n=%d", rec.Code, b.reassignedN)
	}

	// 4. Replace track (reacquire mode)
	rform := url.Values{}
	rform.Set("mode", "reacquire")
	rform.Set("prefer_ytdlp", "1")
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/42/replace", strings.NewReader(rform.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || b.lastTrackID != 42 || !b.lastReplace.PreferYtdlp {
		t.Fatalf("expected 303 and track 42 replace with prefer_ytdlp, got code=%d tid=%d replace=%+v", rec.Code, b.lastTrackID, b.lastReplace)
	}
}
