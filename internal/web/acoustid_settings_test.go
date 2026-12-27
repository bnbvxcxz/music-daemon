// Unit tests for AcoustID fingerprinting in /import and /review and new /settings controls.
package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestWebFingerprintImportAndQuarantine(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	quarantineDir := filepath.Join(stagingDir, "quarantine")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(quarantineDir, 0o755)

	fakeBinDir := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(fakeBinDir, 0o755)
	fakeFpcalc := filepath.Join(fakeBinDir, "fpcalc")
	if err := os.WriteFile(fakeFpcalc, []byte("#!/bin/sh\necho DURATION=195\necho FINGERPRINT=AQAD_TEST_FP\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	acoustIDSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"results": []map[string]any{
				{
					"id":    "r1",
					"score": 0.94,
					"recordings": []map[string]any{
						{
							"id":    "77777777-7777-4777-8777-777777777777",
							"title": "Matched Track",
							"artists": []map[string]any{
								{"id": "88888888-8888-4888-8888-888888888888", "name": "Matched Artist"},
							},
							"releasegroups": []map[string]any{
								{"id": "99999999-9999-4999-8999-999999999999", "title": "Matched Album"},
							},
						},
					},
				},
			},
		})
	}))
	defer acoustIDSrv.Close()

	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	sb.SetQuarantineDir(quarantineDir)
	sb.SetDownloaderConfig(DownloaderConfig{
		AcoustIDAPIKey: "secret-aid-key",
	})
	sb.SetAcoustIDBaseURL(acoustIDSrv.URL)

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// 1. Upload session fingerprint (/import)
	sessID := "deadbeef01020304"
	rawDir := filepath.Join(sb.UploadRoot(context.Background()), sessID, "raw")
	_ = os.MkdirAll(rawDir, 0o755)
	untaggedPath := filepath.Join(rawDir, "track01.flac")
	_ = os.WriteFile(untaggedPath, []byte("flac"), 0o644)

	sess := &UploadSession{
		ID:     sessID,
		Status: "ready",
		Tracks: []UploadTrackPreview{
			{
				RelPath:     "track01.flac",
				Title:       "track01",
				Artist:      "Unknown Artist",
				Album:       "Uploaded Album",
				AlbumArtist: "Unknown Artist",
			},
		},
		TotalTracks: 1,
	}
	if err := sb.SaveUploadSession(context.Background(), sess); err != nil {
		t.Fatalf("saveUploadSession err: %v", err)
	}

	fpRec := httptest.NewRecorder()
	h.ServeHTTP(fpRec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session/"+sessID+"/fingerprint", nil))
	if fpRec.Code != http.StatusOK {
		t.Fatalf("POST /upload/session/%s/fingerprint status = %d: %s", sessID, fpRec.Code, fpRec.Body.String())
	}
	var fpResp struct {
		Identified int                  `json:"identified"`
		Tracks     []UploadTrackPreview `json:"tracks"`
	}
	if err := json.Unmarshal(fpRec.Body.Bytes(), &fpResp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if fpResp.Identified != 1 || len(fpResp.Tracks) != 1 {
		t.Fatalf("unexpected fingerprint response: %+v", fpResp)
	}
	if fpResp.Tracks[0].Title != "Matched Track" || fpResp.Tracks[0].Artist != "Matched Artist" || fpResp.Tracks[0].Album != "Matched Album" || fpResp.Tracks[0].RecordingMBID != "77777777-7777-4777-8777-777777777777" {
		t.Fatalf("unexpected updated track preview: %+v", fpResp.Tracks[0])
	}

	// 2. Quarantine fingerprint (/review)
	qFile := filepath.Join(quarantineDir, "bad.mp3")
	_ = os.WriteFile(qFile, []byte("mp3"), 0o644)

	qForm := url.Values{"path": {qFile}}
	qReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/quarantine/fingerprint", strings.NewReader(qForm.Encode()))
	qReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	qRec := httptest.NewRecorder()
	h.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusOK {
		t.Fatalf("POST /quarantine/fingerprint status = %d: %s", qRec.Code, qRec.Body.String())
	}
	var qResp struct {
		Matches []worker.AcoustIDMatch `json:"matches"`
	}
	if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode quarantine response: %v", err)
	}
	if len(qResp.Matches) != 1 || qResp.Matches[0].Title != "Matched Track" {
		t.Fatalf("unexpected quarantine matches: %+v", qResp.Matches)
	}

	// 3. Reject path outside quarantine dir
	badForm := url.Values{"path": {filepath.Join(musicDir, "other.mp3")}}
	badReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/quarantine/fingerprint", strings.NewReader(badForm.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-quarantine path, got %d", badRec.Code)
	}
}

func TestSettingsRoundtripAcoustIDAndCoverArt(t *testing.T) {
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// Save downloaders with AcoustID fields
	dlForm := url.Values{
		"slskd_url":        {"http://slskd:5030"},
		"acoustid_api_key": {"aid-key-123"},
	}
	dlReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/downloaders", strings.NewReader(dlForm.Encode()))
	dlReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/downloaders status = %d", dlRec.Code)
	}

	// Save extended settings with Cover Art flags
	extForm := url.Values{
		"max_genres":      {"3"},
		"lyrics_mode":     {"sidecar"},
		"fetch_cover_art": {"1"},
		"embed_cover_art": {"1"},
	}
	extReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/extended", strings.NewReader(extForm.Encode()))
	extReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	extRec := httptest.NewRecorder()
	h.ServeHTTP(extRec, extReq)
	if extRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/extended status = %d", extRec.Code)
	}

	// Verify downloaders tab indicates AcoustID is configured without leaking raw secret in DOM
	getDL := httptest.NewRecorder()
	h.ServeHTTP(getDL, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if getDL.Code != http.StatusOK || strings.Contains(getDL.Body.String(), "aid-key-123") || !strings.Contains(getDL.Body.String(), "Configured — leave blank to keep") {
		t.Fatalf("downloaders settings tab should mask AcoustID secret in DOM")
	}

	// Verify schedule tab renders saved cover art flags
	getSched := httptest.NewRecorder()
	h.ServeHTTP(getSched, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=schedule", nil))
	if getSched.Code != http.StatusOK || !strings.Contains(getSched.Body.String(), `name="fetch_cover_art" value="1" checked`) || !strings.Contains(getSched.Body.String(), `name="embed_cover_art" value="1" checked`) {
		t.Fatalf("schedule settings tab missing checked cover art checkboxes")
	}
}
