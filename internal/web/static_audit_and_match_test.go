package web

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestStaticAuditFixesWeb(t *testing.T) {
	// 1. shouldCapRequestBody exempts /settings/restore (not /settings/backup/import),
	// and a >2 MiB POST /settings/restore succeeds through Server.Handler().ServeHTTP.
	reqRestore := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore", bytes.NewReader([]byte("{}")))
	if shouldCapRequestBody(reqRestore, "/settings/restore") {
		t.Fatal("expected /settings/restore to be exempt from default 2 MiB body cap")
	}
	largePad := strings.Repeat("a", (2<<20)+1024)
	largeBackup := `{"version":1,"exported_at":"2026-01-01T00:00:00Z","artists":[],"wanted_items":[],"path_rules":{"standard_template":"{{Artist}}/{{Album}}/{{TrackNum}} - {{Title}}","compilation_template":"Compilations/{{Album}}/{{TrackNum}} - {{Title}}"},"default_monitoring_rule":{"scope":"all","primary_types":["Album"],"quality_profile":"lossless_preferred","cutoff_tier":"flac-standard","note":"` + largePad + `"}}`
	restoreSrv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	restoreReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore?dry_run=1", strings.NewReader(largeBackup))
	restoreReq.Header.Set("Content-Type", "application/json")
	restoreReq.Header.Set("Accept", "application/json")
	restoreRec := httptest.NewRecorder()
	restoreSrv.Handler().ServeHTTP(restoreRec, restoreReq)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf(">2 MiB POST /settings/restore status = %d, want 200 (body=%s)", restoreRec.Code, restoreRec.Body.String())
	}

	// 2. Ambiguous artist match ("Hood") does not auto-select when multiple candidates have 0 local album matches.
	cands, unamb := scoreArtistMatchCandidates("Hood", mb.CatalogSearchResult{
		Artists: []mb.ArtistSearchHit{
			{MBID: "11111111-1111-4111-8111-111111111111", Name: "HOOD", Disambiguation: "Peruvian DJ", Score: 100},
			{MBID: "22222222-2222-4222-8222-222222222222", Name: "Hood", Disambiguation: "UK post-rock band", Score: 95},
		},
	}, map[string]struct{}{"cold house": {}})
	if unamb || len(cands) != 2 {
		t.Fatalf("expected unambiguous=false for ambiguous Hood candidates, got unamb=%v len=%d", unamb, len(cands))
	}

	// 3. Remote match HTML includes clickable MusicBrainz verification links.
	var relBuf, recBuf strings.Builder
	writeReleaseMatchListHTML(&relBuf, []domain.Release{{MBID: "11111111-1111-4111-8111-111111111111", Title: "Cold House", ArtistCredit: "Hood"}})
	writeRecordingMatchListHTML(&recBuf, []mb.RecordingSearchHit{{MBID: "22222222-2222-4222-8222-222222222222", Title: "Branches", ArtistName: "Hood"}})
	if !strings.Contains(relBuf.String(), `https://musicbrainz.org/release/11111111-1111-4111-8111-111111111111`) {
		t.Fatalf("expected release match HTML to link to MusicBrainz: %s", relBuf.String())
	}
	if !strings.Contains(recBuf.String(), `https://musicbrainz.org/recording/22222222-2222-4222-8222-222222222222`) {
		t.Fatalf("expected recording match HTML to link to MusicBrainz: %s", recBuf.String())
	}

	// 4. handleFSBrowse allows "..." directory names and rejects ".." traversal without probing child dirs.
	root := t.TempDir()
	trailDir := filepath.Join(root, "...And You Will Know Us by the Trail of Dead")
	if err := os.MkdirAll(trailDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b := &stubChunk3Backend{fakeWebBackend: &fakeWebBackend{}, rootsOK: false}
	srv, err := NewServer(b, tagger.NewPathGuard([]string{root}, nil))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(trailDir), nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for ...And You Will Know Us directory, got %d: %s", recOK.Code, recOK.Body.String())
	}
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/fs/browse?path="+url.QueryEscape(root+"/../etc"), nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for .. traversal, got %d", recBad.Code)
	}

	// 5. requireWritable gates newly standardized mutating routes with 409 Conflict when roots are read-only.
	for _, route := range []string{
		"/library/merge",
		"/tracks/1/delete",
		"/duplicates/delete",
		"/duplicates/bulk-delete",
		"/quarantine/purge",
		"/albums/local/1/tags",
		"/releases/mbz/11111111-1111-4111-8111-111111111111/tags",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, route, nil))
		if rec.Code != http.StatusConflict {
			t.Fatalf("POST %s when roots not writable = %d, want 409", route, rec.Code)
		}
	}
}

func TestUIA11yAndTemplateInvariantsRound2(t *testing.T) {
	// 1. No undefined --err or --panel-2 in templates.
	tplEntries, err := fs.ReadDir(templateFS, "templates")
	if err != nil {
		t.Fatalf("ReadDir(templates): %v", err)
	}
	for _, ent := range tplEntries {
		b, err := fs.ReadFile(templateFS, "templates/"+ent.Name())
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", ent.Name(), err)
		}
		src := string(b)
		if strings.Contains(src, "var(--err)") || strings.Contains(src, "var(--panel-2)") {
			t.Fatalf("template %s still references undefined CSS var (--err or --panel-2)", ent.Name())
		}
		if strings.Contains(src, `class="modal-backdrop"`) && !strings.Contains(src, `role="dialog"`) {
			t.Fatalf("template %s has .modal-backdrop without role=\"dialog\"", ent.Name())
		}
	}

	// 2. queue_rows.html links release_group items to /release-group/.
	qrBytes, err := fs.ReadFile(templateFS, "templates/queue_rows.html")
	if err != nil {
		t.Fatalf("ReadFile(queue_rows.html): %v", err)
	}
	if !strings.Contains(string(qrBytes), "https://musicbrainz.org/release-group/{{.ActiveMBID}}") {
		t.Fatalf("queue_rows.html missing release-group MusicBrainz link")
	}

	// 3. app.css defines --mono; modals_context.js does not inject raw label via innerHTML.
	cssBytes, err := fs.ReadFile(staticFS, "static/app.css")
	if err != nil {
		t.Fatalf("ReadFile(app.css): %v", err)
	}
	if !strings.Contains(string(cssBytes), "--mono:") {
		t.Fatalf("app.css missing --mono definition")
	}
	ctxBytes, err := fs.ReadFile(staticFS, "static/modals_context.js")
	if err != nil {
		t.Fatalf("ReadFile(modals_context.js): %v", err)
	}
	if strings.Contains(string(ctxBytes), `"<span>" + label`) {
		t.Fatalf("modals_context.js still concatenates raw label into innerHTML")
	}

	// 4. Item 24 invariants: no nested <a><button>, rel="noopener noreferrer", shared partials.
	for _, ent := range tplEntries {
		b, err := fs.ReadFile(templateFS, "templates/"+ent.Name())
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", ent.Name(), err)
		}
		src := string(b)
		if strings.Contains(src, "><button ") && strings.Contains(src, "</button></a>") {
			t.Fatalf("template %s still has nested <a><button>...</button></a>", ent.Name())
		}
		if strings.Contains(src, `rel="noopener"`) {
			t.Fatalf("template %s has rel=\"noopener\" without noreferrer", ent.Name())
		}
	}
}
