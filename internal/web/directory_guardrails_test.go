// Package web tests Chunk 1 safety guardrails, directory validation, fs browse, and path sanity.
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
)

func TestChunk1DirectoryValidationAndSearchOnlyGuardrail(t *testing.T) {
	validMusic := t.TempDir()
	validStaging := t.TempDir()
	guard := tagger.NewPathGuard([]string{validMusic, validStaging}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: validMusic, StagingRoot: validStaging})

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Reject non-existent / non-writable music_root and preserve prior valid config.
	badRoot := filepath.Join(t.TempDir(), "does-not-exist")
	form := url.Values{
		"music_root":   {badRoot},
		"staging_root": {validStaging},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/directories", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid music_root, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "invalid directory configuration") {
		t.Fatalf("expected inline error banner, got: %s", rec.Body.String())
	}
	if len(guard.WritableRoots) == 0 || guard.WritableRoots[0] != validMusic {
		t.Fatalf("expected previous valid roots preserved, got %v", guard.WritableRoots)
	}

	// Unconfigured / non-writable roots trigger search-only 409 Conflict guardrail + banner.
	emptyGuard := tagger.NewPathGuard(nil, nil)
	roBackend := NewStoreBackend(context.Background(), nil, nil, nil, emptyGuard)
	roSrv, err := NewServer(roBackend, emptyGuard)
	if err != nil {
		t.Fatalf("NewServer ro: %v", err)
	}
	roH := roSrv.Handler()

	searchReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search", nil)
	searchRec := httptest.NewRecorder()
	roH.ServeHTTP(searchRec, searchReq)
	if searchRec.Code != http.StatusOK || !strings.Contains(searchRec.Body.String(), "Search-Only Mode") {
		t.Fatalf("expected Search-Only Mode banner on /search, got code=%d", searchRec.Code)
	}

	for _, tc := range []struct {
		path string
		body string
	}{
		{"/library/scan", ""},
		{"/wanted", "kind=release&mbid=11111111-1111-4111-8111-111111111111&artist_name=A&title=B"},
		{"/artists", "mbid=11111111-1111-4111-8111-111111111111&name=Artist"},
		{"/settings/organize/execute", ""},
		{"/quarantine/retry", "path=/tmp/x.flac"},
		{"/upload/session", `{"filename":"a.zip","size_bytes":10}`},
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, tc.path, strings.NewReader(tc.body))
		if tc.body != "" && !strings.HasPrefix(tc.body, "{") {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		roH.ServeHTTP(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("POST %s expected 409 Conflict in search-only mode, got %d (%s)", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestChunk1FSBrowseAndPathSanity(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "Albums")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{root, t.TempDir()}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Traversal rejected
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path=/tmp/../etc", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on traversal, got %d", rec.Code)
	}

	// Valid browse
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(root), nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/fs/browse failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp fsBrowseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode fsBrowseResponse: %v", err)
	}
	if resp.Path != root || !resp.Writable || len(resp.Entries) != 1 || resp.Entries[0].Name != "Albums" {
		t.Fatalf("unexpected browse response: %+v", resp)
	}

	// Reject unscoped flat path template
	form := url.Values{
		"standard_template":    {"{{Artist}}/{{DiscTrack}} - {{Title}}"},
		"compilation_template": {"Various Artists/{{Album}}/{{DiscTrack}} - {{Artist}} - {{Title}}"},
		"single_template":      {"{{Artist}}/Singles/{{Title}}"},
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/paths", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for flat/unscoped template, got %d", rec.Code)
	}

	// Collision abort in ExecuteOrganize
	plan := tagger.OrganizePlan{
		Actions: []tagger.OrganizeAction{
			{Src: filepath.Join(root, "a.flac"), Dst: filepath.Join(root, "dup.flac"), Status: "move"},
			{Src: filepath.Join(root, "b.flac"), Dst: filepath.Join(root, "dup.flac"), Status: "move"},
		},
	}
	if _, err := tagger.ExecuteOrganize(context.Background(), plan, guard); err == nil {
		t.Fatalf("expected ExecuteOrganize to abort on destination collision")
	}
}
