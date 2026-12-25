package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubChunkBBackend struct {
	*fakeWebBackend
	nopExtendedServices
	candidates      []ReplaceCandidate
	lastAssignments []TrackAssignment
	coverData       []byte
	coverExt        string
}

func (s *stubChunkBBackend) RootsWritableStatus(_ context.Context) (bool, string) { return true, "" }
func (s *stubChunkBBackend) PruneDisallowedWanted(context.Context) (int, error)   { return 0, nil }
func (s *stubChunkBBackend) ResetLegacyCustomArtistsToDefault(context.Context, bool) (int, error) {
	return 0, nil
}

func (s *stubChunkBBackend) SearchReplaceCandidates(_ context.Context, _ int64) ([]ReplaceCandidate, error) {
	return s.candidates, nil
}

func (s *stubChunkBBackend) GrabMissingReleaseTracks(_ context.Context, _ string) (int, error) {
	return 0, nil
}

func (s *stubChunkBBackend) ReplaceTrack(_ context.Context, _ int64, _ TrackReplaceInput) (string, error) {
	return "ok", nil
}

func (s *stubChunkBBackend) ReassignReleaseTracks(_ context.Context, _ string, assignments []TrackAssignment) (int, error) {
	s.lastAssignments = assignments
	return len(assignments), nil
}

func (s *stubChunkBBackend) UpdateAlbumCover(_ context.Context, _ domain.AlbumRef, data []byte, ext string, _ bool) error {
	s.coverData = data
	s.coverExt = ext
	return nil
}

func (s *stubChunkBBackend) FooterStatus(_ context.Context) FooterStatus {
	return FooterStatus{ReviewCnt: 3, HealthCnt: 2, QuarantineCnt: 1}
}

func (s *stubChunkBBackend) GetHome(ctx context.Context) (HomeView, error) {
	return HomeView{Footer: s.FooterStatus(ctx)}, nil
}

func TestCandidatesDiskReassignCoverUploadAndCalendarRedirect(t *testing.T) {
	rw := t.TempDir()
	guard := tagger.NewPathGuard([]string{rw}, nil)
	b := &stubChunkBBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		candidates: []ReplaceCandidate{
			{Source: "slskd", Peer: "peer1", Filename: "01 - Track.flac", BitrateKbps: 900, Ext: ".flac"},
		},
	}
	srv, err := NewServer(b, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// 1. Replace candidates partial
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/tracks/10/replace/candidates", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "peer1") || !strings.Contains(rec.Body.String(), "Use Candidate") {
		t.Fatalf("GET /tracks/10/replace/candidates status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Disk-file reassignment
	form := url.Values{
		"disk_path":   {rw + "/unlinked.flac"},
		"disk_slot_0": {"1|2|11111111-1111-1111-1111-111111111111|22222222-2222-2222-2222-222222222222|Track Two"},
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/33333333-3333-3333-3333-333333333333/reassign", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(b.lastAssignments) != 1 || b.lastAssignments[0].Path != rw+"/unlinked.flac" || b.lastAssignments[0].TrackNumber != 2 {
		t.Fatalf("POST reassign status=%d assignments=%+v", rec.Code, b.lastAssignments)
	}

	// 3. Cover upload validation: reject non-image, accept valid PNG
	var badBuf bytes.Buffer
	mw := multipart.NewWriter(&badBuf)
	fw, _ := mw.CreateFormFile("cover_file", "notimage.txt")
	_, _ = fw.Write([]byte("plain text not an image"))
	_ = mw.Close()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/33333333-3333-3333-3333-333333333333/cover", &badBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cover_file, got %d", rec.Code)
	}

	var goodBuf bytes.Buffer
	mw2 := multipart.NewWriter(&goodBuf)
	fw2, _ := mw2.CreateFormFile("cover_file", "cover.png")
	_, _ = fw2.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	_ = mw2.Close()
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/33333333-3333-3333-3333-333333333333/cover", &goodBuf)
	req.Header.Set("Content-Type", mw2.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || b.coverExt != ".png" {
		t.Fatalf("expected 303 and .png cover, got status=%d ext=%q", rec.Code, b.coverExt)
	}

	// 4. Sidebar badges on /
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Review Item(s)") {
		t.Fatalf("GET / missing ReviewCnt attention link: status=%d", rec.Code)
	}
}
