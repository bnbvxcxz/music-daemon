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

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestRootValidationMetricsWebhookAndRestoreDryRun(t *testing.T) {
	rwRoot := t.TempDir()
	roRoot := t.TempDir()
	missingRoot := filepath.Join(t.TempDir(), "does-not-exist")
	guard := tagger.NewPathGuard([]string{rwRoot}, []string{roRoot, missingRoot})
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Settings roots tab shows rw/ro/missing badges
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=roots", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=roots status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"✓ rw: " + rwRoot, "🔒 ro: " + roRoot, "⚠ ro (missing): " + missingRoot, `name="cutoff_tier"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings roots missing %q", want)
		}
	}

	// 2. SaveExtendedSettings persists junk_tag_keys
	form := url.Values{
		"junk_tag_keys": {"comment, encoded_by , custom_junk"},
		"lyrics_mode":   {"both"},
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/extended", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/extended status = %d", rec.Code)
	}
	sv, _ := sb.GetSettings(context.Background())
	if len(sv.HygieneConfig.JunkTagKeys) != 3 || sv.HygieneConfig.JunkTagKeys[2] != "custom_junk" {
		t.Fatalf("expected junk_tag_keys persisted, got %v", sv.HygieneConfig.JunkTagKeys)
	}

	// 3. Test webhook endpoint
	var gotWebhook bool
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		gotWebhook = true
		w.WriteHeader(http.StatusNoContent)
	}))
	defer whSrv.Close()
	srv.webhookClient = whSrv.Client()
	t.Cleanup(func() { srv.webhookClient = nil })

	whForm := url.Values{"webhook_url": {whSrv.URL}}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/test-webhook", strings.NewReader(whForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !gotWebhook {
		t.Fatalf("POST /settings/test-webhook failed: code=%d got=%v", rec.Code, gotWebhook)
	}

	// 4. Backup restore dry-run preview
	snap := BackupSnapshot{
		ExportedAt: "2026-12-12T00:00:00Z",
		Artists:    []ArtistRow{{MBID: "11111111-1111-4111-8111-111111111111", Name: "Boris"}},
		Wanted:     []WantedRow{{ID: 1, Title: "Pink"}},
	}
	snapBytes, _ := json.Marshal(snap)
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore?dry_run=1", bytes.NewReader(snapBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /settings/restore?dry_run=1 status = %d: %s", rec.Code, rec.Body.String())
	}
	var prev BackupPreview
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode dry-run preview: %v", err)
	}
	if prev.Artists != 1 || prev.Wanted != 1 {
		t.Fatalf("unexpected dry-run preview: %+v", prev)
	}

	// 5. /metrics Prometheus endpoint gated behind PROMETHEUS_METRICS=true
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when PROMETHEUS_METRICS is unset, got %d", rec.Code)
	}
	srv.SetPrometheusMetrics(true)
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "music_daemon_library_tracks_total") {
		t.Fatalf("GET /metrics failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Verify ProbeRootStatus handles non-dir file
	tmpFile := filepath.Join(t.TempDir(), "file.txt")
	_ = os.WriteFile(tmpFile, []byte("x"), 0o644)
	rs := ProbeRootStatus(tmpFile, "rw")
	if rs.Exists || rs.Error != "not a directory" {
		t.Fatalf("expected not a directory, got %+v", rs)
	}
	_ = worker.DefaultHygieneConfig()
}
