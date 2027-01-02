package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func newImportTestServer(t *testing.T) (http.Handler, *app.StoreBackend) {
	t.Helper()
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	sc := scanner.New(scanner.RootConfig{WritableRoots: []string{musicRoot, stagingRoot}}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, sc, guard)
	if err := sb.SaveDirectoryConfig(context.Background(), DirectoryConfig{
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
	}); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv.Handler(), sb
}

func TestImportWorkspaceEmptyState(t *testing.T) {
	t.Parallel()
	h, _ := newImportTestServer(t)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /import status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`class="page-header page-header-card"`,
		`id="import-defaults-strip"`,
		`id="import-defaults-toggle"`,
		`id="import-dropbar" class="import-dropbar is-expanded"`,
		`id="import-stage-nav"`,
		`id="import-mobile-tabs"`,
		`id="import-stage-staged"`,
		`id="import-stage-review"`,
		`id="import-stage-history"`,
		`id="upload-sessions-container"`,
		`hx-disinherit="hx-select hx-target hx-swap"`,
		`More in Settings`,
		`Upload…`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /import empty state missing %q", want)
		}
	}
}

func TestImportWorkspaceThreeStagesAndBatchCardAnatomy(t *testing.T) {
	t.Parallel()
	h, sb := newImportTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()

	sessions := []*UploadSession{
		{
			ID:            "aa00000000000001",
			Status:        "uploading",
			Source:        "browser",
			Message:       "Uploading chunks",
			TotalBytes:    1000,
			ReceivedBytes: 400,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:            "aa00000000000002",
			Status:        "paused",
			Source:        "inbox",
			SourcePath:    "/inbox/Paused Album",
			Message:       "Paused by user",
			TotalBytes:    2000,
			ReceivedBytes: 500,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:          "aa00000000000003",
			Status:      "ready",
			Source:      "inbox",
			SourcePath:  "/inbox/Multi Disc OST",
			Message:     "Ready for review",
			TotalTracks: 2,
			AlbumGroups: []app.UploadAlbumGroup{
				{
					Key:            "grp-ost",
					AlbumTitle:     "Multi Disc OST",
					AlbumArtist:    "Composer A feat. Composer B",
					Year:           2024,
					MultiDisc:      true,
					DuplicateCount: 1,
					Tracks: []app.UploadTrackPreview{
						{RelPath: "Disc 1/01.flac", Title: "Opening", Artist: "Composer A", Disc: 1, Track: 1, Quality: "FLAC 24/96", DurationMS: 180000, SizeBytes: 4096, Duplicate: true},
						{RelPath: "Disc 2/01.flac", Title: "Finale", Artist: "Composer B", Disc: 2, Track: 1, Quality: "FLAC 24/96", DurationMS: 240000, SizeBytes: 5120},
					},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:            "aa00000000000004",
			Status:        "importing",
			Source:        "browser",
			Message:       "Moving files",
			ImportedCount: 1,
			TotalTracks:   3,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:            "aa00000000000005",
			Status:        "done",
			Source:        "browser",
			Message:       "Imported",
			ImportedCount: 2,
			TotalTracks:   2,
			ResultURL:     "/albums/local/42",
			ResultLabel:   "View Album",
			CreatedAt:     now,
			UpdatedAt:     now,
		},
	}
	for _, s := range sessions {
		if err := sb.SaveUploadSession(ctx, s); err != nil {
			t.Fatalf("SaveUploadSession %s: %v", s.ID, err)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/import", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /import status = %d", rec.Code)
	}
	body := rec.Body.String()

	for _, want := range []string{
		`id="import-dropbar" class="import-dropbar is-collapsed"`,
		`1 error · 1 waiting · 1 importing · 2 staged`,
		`/inbox/Paused Album`,
		`/inbox/Multi Disc OST`,
		`import-artist-chip">Composer A</span>`,
		`import-artist-chip">Composer B</span>`,
		`data-inbox-filter="all"`,
		`data-inbox-filter="browser"`,
		`data-inbox-filter="inbox"`,
		`data-inbox-filter="attention"`,
		`import-dup-bar`,
		`Replace (Undoable)`,
		`Keep as Edition`,
		`<details class="import-disc-accordion">`,
		`Disc 1`,
		`Disc 2`,
		`href="/albums/local/42"`,
		`href="/audit"`,
		`data-import-action="import-batch"`,
		`data-import-action="search-mb"`,
		`data-import-action="fingerprint-batch"`,
		`data-import-action="keep-local-tags"`,
		`data-import-action="stage-only"`,
		`data-import-action="discard-batch"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /import active state missing %q", want)
		}
	}

	// Disc accordions must be collapsed by default.
	if strings.Contains(body, `<details class="import-disc-accordion" open`) {
		t.Fatalf("expected disc accordions to be collapsed by default")
	}
	// Cover placeholder must reference an existing static asset.
	if strings.Contains(body, `/static/placeholder-cover.svg`) {
		t.Fatalf("unexpected missing asset /static/placeholder-cover.svg")
	}
	if !strings.Contains(body, `/static/placeholder.svg`) {
		t.Fatalf("expected /static/placeholder.svg fallback cover")
	}

	// Enforce max 2 visible header controls per batch card (1 Import button + 1 overflow menu).
	idx := strings.Index(body, `class="import-batch-actions actions"`)
	if idx < 0 {
		t.Fatalf("missing .import-batch-actions container")
	}
	end := strings.Index(body[idx:], `<details class="menu">`)
	if end < 0 {
		t.Fatalf("missing overflow menu inside .import-batch-actions")
	}
	actionHeader := body[idx : idx+end]
	if btnCount := strings.Count(actionHeader, "<button "); btnCount != 1 {
		t.Fatalf("expected exactly 1 visible button before overflow menu in batch card header, got %d:\n%s", btnCount, actionHeader)
	}

	// Partial refresh endpoint must return 3-stage workspace without layout chrome.
	partRec := httptest.NewRecorder()
	h.ServeHTTP(partRec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/import/sessions", nil))
	if partRec.Code != http.StatusOK {
		t.Fatalf("GET /import/sessions status = %d", partRec.Code)
	}
	partBody := partRec.Body.String()
	if strings.Contains(partBody, `id="audio-preview-bar"`) {
		t.Fatalf("GET /import/sessions partial must not include audio dock chrome")
	}
	if !strings.Contains(partBody, `id="import-stage-review"`) {
		t.Fatalf("GET /import/sessions partial missing stage review section")
	}
}

func TestCreateUploadSessionSourceAndSourcePath(t *testing.T) {
	t.Parallel()
	h, _ := newImportTestServer(t)

	// Explicit inbox source.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session",
		strings.NewReader(`{"source":"inbox","source_path":"/inbox/Artist - Album","files":[{"relpath":"01.flac","size":10}]}`))
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("POST /upload/session (inbox) status = %d (%s)", rec1.Code, rec1.Body.String())
	}
	var s1 UploadSession
	if err := json.Unmarshal(rec1.Body.Bytes(), &s1); err != nil {
		t.Fatal(err)
	}
	if s1.Source != "inbox" || s1.SourcePath != "/inbox/Artist - Album" {
		t.Fatalf("got source=%q source_path=%q, want inbox + /inbox/Artist - Album", s1.Source, s1.SourcePath)
	}

	// Default source falls back to browser.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/upload/session",
		strings.NewReader(`{"files":[{"relpath":"02.flac","size":10}]}`))
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /upload/session (default) status = %d (%s)", rec2.Code, rec2.Body.String())
	}
	var s2 UploadSession
	if err := json.Unmarshal(rec2.Body.Bytes(), &s2); err != nil {
		t.Fatal(err)
	}
	if s2.Source != "browser" {
		t.Fatalf("got default source=%q, want browser", s2.Source)
	}
}
