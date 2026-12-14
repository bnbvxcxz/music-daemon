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

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type lyricsSettingsRoundtripBackend struct {
	*fakeWebBackend
	savedLyricsCfg lyrics.Config
}

func (b *lyricsSettingsRoundtripBackend) GetLyricsConfig(context.Context) lyrics.Config {
	return b.savedLyricsCfg
}

func (b *lyricsSettingsRoundtripBackend) SaveLyricsConfig(_ context.Context, cfg lyrics.Config) error {
	b.savedLyricsCfg = lyrics.NormalizeConfig(cfg)
	return nil
}

func TestLyricsProviderSettingsAndELRCInspect(t *testing.T) {
	be := &lyricsSettingsRoundtripBackend{
		fakeWebBackend: &fakeWebBackend{},
		savedLyricsCfg: lyrics.DefaultConfig(),
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}

	form := url.Values{
		"priority":       {"netease,lrclib,lyricsovh"},
		"prov_netease":   {"1"},
		"prov_lrclib":    {"1"},
		"prov_lyricsovh": {"0"},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/lyrics", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/lyrics status = %d, want 303", rec.Code)
	}
	if len(be.savedLyricsCfg.Priority) == 0 || be.savedLyricsCfg.Priority[0] != lyrics.ProviderNetEase || be.savedLyricsCfg.EnabledProviders[lyrics.ProviderLyricsOVH] {
		t.Fatalf("unexpected saved lyrics config: %+v", be.savedLyricsCfg)
	}

	// Render /settings?tab=schedule and confirm provider list is rendered.
	getReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=schedule", nil)
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Lyrics Providers (Priority Order)") {
		t.Fatalf("expected Lyrics Providers card on /settings?tab=schedule (status %d)", getRec.Code)
	}

	// Verify FormatPlainLyrics keeps eLRC formatting clean without altering raw stored lyrics.
	elrc := "[00:10.50]<00:10.50>Hello <00:11.00>world"
	if plain := lyrics.FormatPlainLyrics(elrc); plain != "Hello world" {
		t.Fatalf("FormatPlainLyrics = %q, want Hello world", plain)
	}
}

func TestActorAuditFilterBackupAndRevertEndpoint(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "music")
	staging := filepath.Join(root, "staging")
	if err := os.MkdirAll(filepath.Join(music, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{music, staging}, nil)
	sb := NewStoreBackend(context.Background(), nil, nil, scanner.New(scanner.RootConfig{WritableRoots: []string{music}}, nil), guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: music, StagingRoot: staging})

	cover := filepath.Join(music, "Artist", "Album", "cover.jpg")
	lrc := filepath.Join(music, "Artist", "Album", "01.lrc")
	if err := os.WriteFile(cover, []byte("orig-cover"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lrc, []byte("[00:01.00]Orig"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctxAlice := domain.WithActor(context.Background(), "alice")
	if err := sb.WriteCoverWithAudit(ctxAlice, cover, []byte("new-cover"), "album cover updated"); err != nil {
		t.Fatal(err)
	}
	if err := sb.WriteLyricsSidecarWithAudit(ctxAlice, lrc, "[00:01.00]<00:01.00>Alice <00:01.50>eLRC"); err != nil {
		t.Fatal(err)
	}

	// Verify eLRC was preserved intact inside .lrc sidecar.
	rawLRC, err := os.ReadFile(lrc)
	if err != nil || !strings.Contains(string(rawLRC), "<00:01.50>eLRC") {
		t.Fatalf("expected eLRC word timestamps preserved in %s, got %q (%v)", lrc, string(rawLRC), err)
	}

	// Modify cover externally so Alice's cover_write fails hash verification without clobbering.
	if err := os.WriteFile(cover, []byte("manual-cover"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}

	// Render /audit?actor=alice -> redirects to /logs?tab=audit&actor=alice, which displays Actor column + Revert button.
	redirReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/audit?actor=alice", nil)
	redirRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(redirRec, redirReq)
	if redirRec.Code != http.StatusSeeOther || !strings.Contains(redirRec.Header().Get("Location"), "/logs?") {
		t.Fatalf("GET /audit?actor=alice status=%d location=%q", redirRec.Code, redirRec.Header().Get("Location"))
	}
	getReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/logs?tab=audit&actor=alice", nil)
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), "Revert Unreverted Actions by alice") {
		t.Fatalf("GET /logs?tab=audit&actor=alice status=%d body missing actor revert control", getRec.Code)
	}

	// POST /audit/revert-actor for alice (JSON) -> restores lrc, skips modified cover cleanly.
	form := url.Values{"actor": {"alice"}}
	postReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/audit/revert-actor", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.Header.Set("Accept", "application/json")
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /audit/revert-actor status=%d body=%s", postRec.Code, postRec.Body.String())
	}
	var sum worker.ActorRevertSummary
	if err := json.NewDecoder(postRec.Body).Decode(&sum); err != nil {
		t.Fatal(err)
	}
	if sum.Reverted != 1 || sum.Skipped != 1 {
		t.Fatalf("revert summary = %+v, want Reverted=1 Skipped=1", sum)
	}
	restoredLRC, _ := os.ReadFile(lrc)
	if strings.TrimSpace(string(restoredLRC)) != "[00:01.00]Orig" {
		t.Fatalf("lrc after actor revert = %q, want [00:01.00]Orig", string(restoredLRC))
	}
	keptCover, _ := os.ReadFile(cover)
	if string(keptCover) != "manual-cover" {
		t.Fatalf("externally modified cover was clobbered: %q", string(keptCover))
	}
	if !isAdminRoute("/audit/revert-actor") {
		t.Fatal("expected /audit/revert-actor to be gated as admin route")
	}
}
