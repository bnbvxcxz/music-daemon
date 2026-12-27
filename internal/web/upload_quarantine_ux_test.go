package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubQuarantineTriageBackend struct {
	*StoreBackend
	forcePath string
	forceMBID string
}

func (b *stubQuarantineTriageBackend) ForceImportQuarantine(_ context.Context, path, releaseMBID string) error {
	b.forcePath = path
	b.forceMBID = releaseMBID
	return nil
}

func TestDeleteUploadSessionAndForceImportQuarantine(t *testing.T) {
	staging := t.TempDir()
	music := t.TempDir()
	guard := tagger.NewPathGuard([]string{music, staging}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{
		MusicRoot:   music,
		StagingRoot: staging,
	})

	// Create a fake upload session directory
	sessID := "sess-discard-1"
	sessDir := filepath.Join(sb.UploadRoot(context.Background()), sessID)
	if err := os.MkdirAll(filepath.Join(sessDir, "raw"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "session.json"), []byte(`{"id":"sess-discard-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Invalid session ID rejected
	req := httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/upload/session/..bad/delete", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("expected invalid session id rejection, got 200")
	}

	// Valid DELETE /upload/session/{id}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodDelete, "/upload/session/"+sessID, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE /upload/session/%s status = %d: %s", sessID, rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(sessDir); !os.IsNotExist(err) {
		t.Fatalf("expected session dir %s to be deleted", sessDir)
	}

	// Test ForceImportQuarantine handler
	be := &stubQuarantineTriageBackend{StoreBackend: sb}
	srv2, err := NewServer(be, guard)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"path":         {filepath.Join(staging, "quarantine", "bad.flac")},
		"release_mbid": {"11111111-1111-4111-8111-111111111111"},
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/quarantine/force-import", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.forceMBID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("POST /quarantine/force-import failed: code=%d mbid=%q", rec.Code, be.forceMBID)
	}

	// Attach to Album (require_mbid=1) rejects empty or invalid MBID with 400.
	badAttach := url.Values{
		"path":         {filepath.Join(staging, "quarantine", "bad.flac")},
		"require_mbid": {"1"},
		"release_mbid": {""},
	}
	reqBad := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/quarantine/force-import", strings.NewReader(badAttach.Encode()))
	reqBad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recBad := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty release_mbid with require_mbid=1, got %d", recBad.Code)
	}
}
