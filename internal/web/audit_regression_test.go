package web

import (
	"context"
	"encoding/json"
	"errors"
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

type setupFailBackend struct {
	*fakeWebBackend
	failPathRules bool
}

func (b *setupFailBackend) SavePathRules(ctx context.Context, rules tagger.PathRulesConfig, defaultRule MonitoringRule) error {
	if b.failPathRules {
		return errors.New("db write failed")
	}
	return b.fakeWebBackend.SavePathRules(ctx, rules, defaultRule)
}

func TestSection5RoutesMiddlewareAndTemplates(t *testing.T) {
	// 1. /ping is exempt from /setup first-run redirect.
	fb := &fakeWebBackend{}
	srvSetup, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	srvSetup.setupPrompt = true
	hSetup := srvSetup.Handler()
	recPing := httptest.NewRecorder()
	hSetup.ServeHTTP(recPing, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/ping", nil))
	if recPing.Code != http.StatusNoContent {
		t.Fatalf("GET /ping during setup = %d, want 204", recPing.Code)
	}

	// 2. Newly wrapped disk-mutating routes return 409 Conflict when roots are missing/read-only.
	srvRO, err := NewServer(&stubChunk3Backend{fakeWebBackend: &fakeWebBackend{}, rootsOK: false}, nil)
	if err != nil {
		t.Fatal(err)
	}
	hRO := srvRO.Handler()
	roRoutes := []string{
		"/tracks/1/tags",
		"/tracks/1/lyrics",
		"/tracks/1/cover",
		"/albums/local/1/cover",
		"/releases/mbz/11111111-1111-4111-8111-111111111111/cover",
		"/releases/11111111-1111-4111-8111-111111111111/cover",
		"/releases/mbz/11111111-1111-4111-8111-111111111111/delete",
		"/releases/11111111-1111-4111-8111-111111111111/delete",
		"/audit/1/undo",
		"/maintenance/health/corrupt/delete-all",
		"/maintenance/health/corrupt/retry-all",
		"/maintenance/health/corrupt/1/retry",
		"/queue/retry-failed",
		"/activity/missing/grab-all",
	}
	for _, route := range roRoutes {
		rec := httptest.NewRecorder()
		hRO.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodPost, route, nil))
		if rec.Code != http.StatusConflict {
			t.Fatalf("POST %s without writable roots = %d, want 409", route, rec.Code)
		}
	}

	// 3. expensiveRouteTier covers /search/results, /releases/mbz/, /release-groups/mbz/, /labels/.
	for _, p := range []string{
		"/search/results",
		"/releases/mbz/11111111-1111-4111-8111-111111111111",
		"/release-groups/mbz/11111111-1111-4111-8111-111111111111",
		"/labels/11111111-1111-4111-8111-111111111111",
	} {
		if _, _, _, ok := expensiveRouteTier(p); !ok {
			t.Fatalf("expensiveRouteTier(%q) = false, want true", p)
		}
	}

	// 4. BackupPreview.HasDirs and HasSettings reflect Directories and extended configs.
	dryReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore?dry_run=1", strings.NewReader(`{"version":1,"directories":{"music_root":"/music","staging_root":"/staging"},"sleep_config":{"manual_sleep":true}}`))
	dryReq.Header.Set("Content-Type", "application/json")
	dryReq.Header.Set("Accept", "application/json")
	dryRec := httptest.NewRecorder()
	hRO.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK {
		t.Fatalf("dry-run restore = %d: %s", dryRec.Code, dryRec.Body.String())
	}
	var prev BackupPreview
	if err := json.Unmarshal(dryRec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if !prev.HasDirs || !prev.HasSettings {
		t.Fatalf("BackupPreview = %+v, want HasDirs=true HasSettings=true", prev)
	}

	// 5. handleSetupSubmit returns HTTP 500 when SavePathRules fails.
	musicDir := t.TempDir()
	stagingDir := t.TempDir()
	failBe := &setupFailBackend{fakeWebBackend: &fakeWebBackend{}, failPathRules: true}
	srvFail, err := NewServer(failBe, nil)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"music_root": {musicDir}, "staging_root": {stagingDir}}
	setupReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	setupReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setupRec := httptest.NewRecorder()
	srvFail.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /setup on SavePathRules failure = %d, want 500", setupRec.Code)
	}

	// 6. settings.html openTierEditorModal uses textContent (no ${tier} HTML interpolation)
	// and search.js stores/invokes mdSearchResolvers on cancel.
	settingsHTML, err := os.ReadFile(filepath.Join("templates", "settings.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(settingsHTML), "${tier}") {
		t.Fatal("settings.html still interpolates ${tier} into innerHTML")
	}
	searchJS, err := os.ReadFile(filepath.Join("static", "search.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(searchJS), "mdSearchResolvers") {
		t.Fatal("search.js missing mdSearchResolvers cleanup on cancel")
	}
	_ = domain.WantedStatusPending
	_ = mb.ArtistProfile{}
}
