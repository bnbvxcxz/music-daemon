package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestResumableUploadSessionAndSettingsDirectories(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	roRoot := filepath.Join(tmp, "ro")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)
	_ = os.MkdirAll(roRoot, 0o755)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sc := scanner.New(scanner.RootConfig{WritableRoots: []string{musicRoot, stagingRoot}}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, sc, guard)
	_ = sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{
		MusicRoot:     musicRoot,
		StagingRoot:   stagingRoot,
		ReadOnlyRoots: []string{roRoot},
	})

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Test settings tabs + POST /settings/directories
	for _, tab := range []string{"roots", "downloaders", "upgrades", "schedule", "backup"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab="+tab, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /settings?tab=%s status = %d", tab, rec.Code)
		}
	}
	form := url.Values{
		"music_root":      {musicRoot},
		"staging_root":    {stagingRoot},
		"read_only_roots": {roRoot},
	}
	dirReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/directories", strings.NewReader(form.Encode()))
	dirReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dirRec := httptest.NewRecorder()
	h.ServeHTTP(dirRec, dirReq)
	if dirRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/directories status = %d", dirRec.Code)
	}
	if len(guard.ReadOnlyRoots) != 1 || guard.ReadOnlyRoots[0] != roRoot {
		t.Fatalf("expected ReadOnlyRoots=%v, got %v", []string{roRoot}, guard.ReadOnlyRoots)
	}

	// 2. Test GET /import
	impRec := httptest.NewRecorder()
	h.ServeHTTP(impRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil))
	if impRec.Code != http.StatusOK {
		t.Fatalf("GET /import status = %d", impRec.Code)
	}

	// 3. Test chunked resumable upload session
	createBody := `{"files":[{"relpath":"Album/01 - Track.flac","size":10}]}`
	cRec := httptest.NewRecorder()
	h.ServeHTTP(cRec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session", strings.NewReader(createBody)))
	if cRec.Code != http.StatusOK {
		t.Fatalf("POST /upload/session status = %d (%s)", cRec.Code, cRec.Body.String())
	}
	var sess UploadSession
	if err := json.Unmarshal(cRec.Body.Bytes(), &sess); err != nil {
		t.Fatalf("unmarshal session: %v", err)
	}

	// Chunk 1: bytes 0..5
	ch1 := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sess.ID+"/chunk?relpath=Album/01%20-%20Track.flac&offset=0&total=10", bytes.NewReader([]byte("hello")))
	ch1Rec := httptest.NewRecorder()
	h.ServeHTTP(ch1Rec, ch1)
	if ch1Rec.Code != http.StatusOK {
		t.Fatalf("chunk 1 status = %d (%s)", ch1Rec.Code, ch1Rec.Body.String())
	}

	// Verify GET /upload/session/{id} reports 5 received bytes for resume
	gRec := httptest.NewRecorder()
	h.ServeHTTP(gRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/upload/session/"+sess.ID, nil))
	if gRec.Code != http.StatusOK {
		t.Fatalf("GET /upload/session status = %d", gRec.Code)
	}
	var resumed UploadSession
	_ = json.Unmarshal(gRec.Body.Bytes(), &resumed)
	if resumed.ReceivedBytes != 5 || len(resumed.Files) != 1 || resumed.Files[0].Done {
		t.Fatalf("unexpected resumed session state: %+v", resumed)
	}

	// Chunk 2: bytes 5..10
	ch2 := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/upload/session/"+sess.ID+"/chunk?relpath=Album/01%20-%20Track.flac&offset=5&total=10", bytes.NewReader([]byte("world")))
	ch2Rec := httptest.NewRecorder()
	h.ServeHTTP(ch2Rec, ch2)
	if ch2Rec.Code != http.StatusOK {
		t.Fatalf("chunk 2 status = %d", ch2Rec.Code)
	}

	rawFile := filepath.Join(stagingRoot, ".uploads", sess.ID, "raw", "Album", "01 - Track.flac")
	got, err := os.ReadFile(rawFile)
	if err != nil || string(got) != "helloworld" {
		t.Fatalf("uploaded file = %q (err=%v), want helloworld", string(got), err)
	}
}
