package web

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSlskdLeechWarningAndUpdateNoticeInHealthAndFooter(t *testing.T) {
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	reg := domain.NewServiceHealthRegistry()
	reg.Set("slskd", true, "Connected, LoggedIn")
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured:      true,
		Reachable:       true,
		Version:         "0.22.1",
		LatestVersion:   "0.22.3",
		UpdateAvailable: true,
		SharesLoaded:    true,
		ShareCount:      0,
		SharedDirs:      0,
		SharedFiles:     0,
		NotSharing:      true,
		Detail:          "Connected, LoggedIn",
	})

	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: tmp, StagingRoot: tmp})
	sb.SetHealthRegistry(reg)
	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. / (home) renders the non-dismissible leech banner, while /health renders the leech warning and update badge without duplicating the home banner.
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d: %s", homeRec.Code, homeRec.Body.String())
	}
	homeBody := homeRec.Body.String()
	for _, want := range []string{"slskd Not Sharing", "slskd-leech-banner", "Soulseek peers may block or deprioritize transfers until shares are configured."} {
		if !strings.Contains(homeBody, want) {
			t.Fatalf("GET / missing %q", want)
		}
	}
	if strings.Contains(homeBody, "slskd-leech-dismiss") {
		t.Fatal("anti-leech banner must not be dismissible")
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Not Sharing / Leech Warning",
		"/static/htmx.min.js",
		`data-ui-action="player-play"`,
		"slskd: not sharing",
		"Update available: 0.22.3",
		"slskd update: 0.22.3",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/health missing %q", want)
		}
	}
	if strings.Contains(body, `id="slskd-leech-banner"`) {
		t.Fatal("/health must not render #slskd-leech-banner (homepage only)")
	}
	if strings.Contains(body, "unpkg.com") {
		t.Fatal("layout unexpectedly references external unpkg.com CDN")
	}

	// Verify embedded /static/* assets are served locally with proper headers.
	htmxRec := httptest.NewRecorder()
	h.ServeHTTP(htmxRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/htmx.min.js", nil))
	if htmxRec.Code != http.StatusOK || !strings.Contains(htmxRec.Header().Get("Content-Type"), "javascript") || htmxRec.Body.Len() < 10000 {
		t.Fatalf("GET /static/htmx.min.js = %d ct=%q len=%d", htmxRec.Code, htmxRec.Header().Get("Content-Type"), htmxRec.Body.Len())
	}
	cssRec := httptest.NewRecorder()
	h.ServeHTTP(cssRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/app.css", nil))
	if cssRec.Code != http.StatusOK || !strings.Contains(cssRec.Header().Get("Content-Type"), "text/css") || !strings.Contains(cssRec.Header().Get("Cache-Control"), "max-age=") || cssRec.Body.Len() < 1000 {
		t.Fatalf("GET /static/app.css = %d ct=%q cc=%q len=%d", cssRec.Code, cssRec.Header().Get("Content-Type"), cssRec.Header().Get("Cache-Control"), cssRec.Body.Len())
	}
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Header().Get("Content-Type"), "javascript") || jsRec.Header().Get("Cache-Control") != "public, max-age=0, must-revalidate" || jsRec.Header().Get("ETag") == "" || jsRec.Body.Len() < 5000 {
		t.Fatalf("GET /static/core.js = %d ct=%q cc=%q etag=%q len=%d", jsRec.Code, jsRec.Header().Get("Content-Type"), jsRec.Header().Get("Cache-Control"), jsRec.Header().Get("ETag"), jsRec.Body.Len())
	}
	revalReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil)
	revalReq.Header.Set("If-None-Match", jsRec.Header().Get("ETag"))
	revalRec := httptest.NewRecorder()
	h.ServeHTTP(revalRec, revalReq)
	if revalRec.Code != http.StatusNotModified {
		t.Fatalf("GET /static/core.js If-None-Match = %d, want 304", revalRec.Code)
	}

	// 2. When slskd is sharing and up to date, neither warning nor update badge is shown.
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured:      true,
		Reachable:       true,
		Version:         "0.22.3",
		UpdateAvailable: false,
		SharesLoaded:    true,
		ShareCount:      1,
		SharedDirs:      5,
		SharedFiles:     50,
		NotSharing:      false,
		Detail:          "Connected, LoggedIn",
	})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/health", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /health (healthy) status = %d", rec2.Code)
	}
	body2 := rec2.Body.String()
	for _, unwanted := range []string{"Not Sharing / Leech Warning", "slskd: not sharing", "Update available:"} {
		if strings.Contains(body2, unwanted) {
			t.Fatalf("/health unexpectedly contains %q when sharing and up-to-date", unwanted)
		}
	}
	if !strings.Contains(body2, "50</strong> files") {
		t.Fatalf("expected share file count in /health")
	}

	// 3. When slskd is banned/disconnected from Soulseek, show prominent red banner & badge.
	reg.Set("slskd", false, "slskd: banned / disconnected from Soulseek")
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured:   true,
		Reachable:    true,
		Disconnected: true,
		BanReason:    "slskd: banned / disconnected from Soulseek",
		Detail:       "slskd: banned / disconnected from Soulseek",
	})
	for _, p := range []string{"/", "/health"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "slskd: banned / disconnected from Soulseek") {
			t.Fatalf("GET %s missing slskd ban alert: status=%d", p, rec.Code)
		}
	}

	// 4. Settings renders dismissible slskd upload-limit tip & static JS persists 14d cookie dismissal.
	setRec := httptest.NewRecorder()
	h.ServeHTTP(setRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if setRec.Code != http.StatusOK || !strings.Contains(setRec.Body.String(), `id="slskd-throttle-reminder"`) || !strings.Contains(setRec.Body.String(), `id="slskd-throttle-dismiss-btn"`) || !strings.Contains(setRec.Body.String(), "Dismiss for 14 days") {
		t.Fatalf("GET /settings?tab=downloaders missing dismissible slskd upload throttling reminder: status=%d", setRec.Code)
	}
	if !strings.Contains(jsRec.Body.String(), "md_slskd_throttle_dismissed") || !strings.Contains(jsRec.Body.String(), "max-age=1209600") {
		t.Fatalf("/static/core.js missing 14-day slskd throttle reminder persistence")
	}

	// 5. Auto-hide #slskd-throttle-reminder when both upload limits are configured below math.MaxInt32.
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured:       true,
		Reachable:        true,
		UploadSlots:      10,
		UploadSpeedLimit: 512,
		UploadThrottled:  true,
		Detail:           "Connected, LoggedIn",
	})
	throttledRec := httptest.NewRecorder()
	h.ServeHTTP(throttledRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if throttledRec.Code != http.StatusOK || strings.Contains(throttledRec.Body.String(), `id="slskd-throttle-reminder"`) {
		t.Fatalf("expected #slskd-throttle-reminder hidden when upload slots and speed limit are configured, status=%d", throttledRec.Code)
	}

	// Keep #slskd-throttle-reminder visible when either limit is missing or at the unlimited sentinel.
	for _, snap := range []domain.SlskdHealthSnapshot{
		{Configured: true, Reachable: true, UploadSlots: 10, UploadSpeedLimit: 0},
		{Configured: true, Reachable: true, UploadSlots: 0, UploadSpeedLimit: 512},
		{Configured: true, Reachable: true, UploadSlots: 10, UploadSpeedLimit: math.MaxInt32},
		{Configured: true, Reachable: true},
	} {
		reg.SetSlskd(snap)
		unthrottledRec := httptest.NewRecorder()
		h.ServeHTTP(unthrottledRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
		if unthrottledRec.Code != http.StatusOK || !strings.Contains(unthrottledRec.Body.String(), `id="slskd-throttle-reminder"`) {
			t.Fatalf("expected #slskd-throttle-reminder visible for unthrottled/unknown snapshot %+v, status=%d", snap, unthrottledRec.Code)
		}
	}
}
