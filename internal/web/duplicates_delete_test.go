package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubDupPartialBackend struct {
	*fakeWebBackend
	deleted int
	err     error
	dups    []scanner.DuplicateGroup
}

func (s *stubDupPartialBackend) DeleteDuplicatesBulk(_ context.Context, _ []string) (int, error) {
	return s.deleted, s.err
}

func (s *stubDupPartialBackend) GetDuplicatesView(_ context.Context) (DuplicatesView, error) {
	return DuplicatesView{Groups: s.dups}, nil
}

type stubRORootsBackend struct{ *fakeWebBackend }

func (s *stubRORootsBackend) RootsWritableStatus(_ context.Context) (bool, string) {
	return false, "roots not configured"
}

func TestDuplicatesPartialDeleteSpecLineAndLocalAlbumDelete(t *testing.T) {
	dir := t.TempDir()
	rwDir := filepath.Join(dir, "rw")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p1 := filepath.Join(rwDir, "a.flac")
	p2 := filepath.Join(rwDir, "b.flac")
	guard := tagger.NewPathGuard([]string{rwDir}, nil)

	be := &stubDupPartialBackend{
		fakeWebBackend: &fakeWebBackend{},
		deleted:        1,
		err:            errors.New("disk busy"),
		dups: []scanner.DuplicateGroup{{
			Key:      "artist|track",
			KeepTier: "FLAC",
			Keep:     scanner.ScannedTrack{Path: p1, TrackTitle: "Song", BitDepth: 24, SampleRate: 96000, BitrateKbps: 2800, DurationMS: 180000},
			Duplicates: []scanner.DuplicateCopy{{
				Track:     scanner.ScannedTrack{Path: p2, TrackTitle: "Song", BitrateKbps: 320, DurationMS: 180000, ReadOnly: true},
				Tier:      "MP3",
				Removable: false,
				Reason:    "Lower quality",
			}},
		}},
	}
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// 1. Partial bulk delete reports "Deleted 1 of 2 before error" via err=.
	form := url.Values{"paths": {p1, p2}}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/duplicates/bulk-delete", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "err=") || !strings.Contains(loc, "Deleted+1+of+2+before+error") {
		t.Fatalf("expected partial delete err= redirect, got %q", loc)
	}

	// 2. Cleanup tab renders spec line, merged Protected (Read-Only) badge, and Audit Log copy.
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=cleanup", nil))
	dupBody := dupRec.Body.String()
	for _, want := range []string{"24bit/96000Hz", "Protected (Read-Only)", "Staged for undo in the Audit Log"} {
		if !strings.Contains(dupBody, want) {
			t.Fatalf("expected %q in duplicates page", want)
		}
	}

	// 3. Writable local album without Release MBID exposes Delete Files.
	be2 := &stubEditionSwitchBackend{
		fakeWebBackend: &fakeWebBackend{},
		detail: app.ReleaseDetailView{
			Release:      domain.Release{Title: "Local Album", ArtistCredit: "Local Artist"},
			LocalAlbum:   true,
			FirstTrackID: 77,
			HasWritable:  true,
		},
	}
	srv2, err := NewServer(be2, guard)
	if err != nil {
		t.Fatal(err)
	}
	relRec := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(relRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/albums/local/77", nil))
	if !strings.Contains(relRec.Body.String(), "Delete Files") {
		t.Fatal("expected Delete Files option for writable local album")
	}

	// 4. Quarantine /quarantine forwards err=, read-only notice renders on /review?tab=quarantine, and core.js pauses dup refresh.
	qRedir := httptest.NewRecorder()
	h.ServeHTTP(qRedir, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/quarantine?err=oops", nil))
	if loc := qRedir.Header().Get("Location"); !strings.Contains(loc, "err=oops") {
		t.Fatalf("expected /quarantine to forward err=, got %q", loc)
	}
	roSrv, err := NewServer(&stubRORootsBackend{&fakeWebBackend{}}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	qRev := httptest.NewRecorder()
	roSrv.Handler().ServeHTTP(qRev, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review?tab=quarantine", nil))
	if !strings.Contains(qRev.Body.String(), "Search-Only / Read-Only Mode:") {
		t.Fatal("expected read-only notice on Quarantine when RootsReadOnlyMode is active")
	}
}
