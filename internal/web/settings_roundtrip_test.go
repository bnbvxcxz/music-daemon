package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type settingsRoundtripBackend struct {
	*StoreBackend
	savedSleep   worker.SleepConfig
	savedHygiene worker.HygieneConfig
	savedPrefs   worker.ReleasePreferences
	toggledSleep bool
}

func (b *settingsRoundtripBackend) GetSettings(_ context.Context) (SettingsView, error) {
	return SettingsView{
		SleepConfig:   b.savedSleep,
		HygieneConfig: b.savedHygiene,
		ReleasePrefs:  b.savedPrefs,
		ScheduleMode:  "active",
	}, nil
}

func (b *settingsRoundtripBackend) SaveExtendedSettings(_ context.Context, s worker.SleepConfig, h worker.HygieneConfig, p worker.ReleasePreferences) error {
	b.savedSleep = s
	b.savedHygiene = h
	b.savedPrefs = p
	return nil
}

func (b *settingsRoundtripBackend) ToggleSleepMode(_ context.Context, manual bool) error {
	b.toggledSleep = manual
	return nil
}

func TestSettingsExtendedRenderAndRoundTripNoDataLoss(t *testing.T) {
	be := &settingsRoundtripBackend{
		StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil),
		savedSleep:   worker.DefaultSleepConfig(),
		savedHygiene: worker.HygieneConfig{
			GenreAliases: map[string]string{"dnb": "Drum and Bass", "hip hop": "Hip-Hop"},
			MaxGenres:    4,
			LyricsMode:   "both",
		},
		savedPrefs: worker.ReleasePreferences{
			PreferredCountries:  []string{"JP", "US"},
			PreferredMedia:      []string{"CD"},
			PreferPseudoRelease: true,
		},
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. Render /settings?tab=schedule and verify genre_aliases, lyrics_mode, and prefer_pseudo_release are populated.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=schedule", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=schedule status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `value="dnb=Drum and Bass, hip hop=Hip-Hop"`) {
		t.Fatalf("expected populated genre_aliases value in rendered HTML")
	}
	if !strings.Contains(body, `<option value="both" selected>`) {
		t.Fatalf("expected lyrics_mode=both selected in rendered HTML")
	}
	if !strings.Contains(body, `name="prefer_pseudo_release" value="1" checked`) {
		t.Fatalf("expected prefer_pseudo_release checked in rendered HTML")
	}

	// 2. Submit POST /settings/extended and verify values round-trip cleanly.
	form := url.Values{
		"window_start":          {"22:00"},
		"window_end":            {"06:00"},
		"idle_grace_minutes":    {"15"},
		"scan_minutes":          {"30"},
		"discography_hours":     {"6"},
		"missing_hours":         {"12"},
		"cleanup_hours":         {"24"},
		"max_genres":            {"4"},
		"genre_aliases":         {"dnb=Drum and Bass, hip hop=Hip-Hop"},
		"lyrics_mode":           {"embed"},
		"prefer_pseudo_release": {"1"},
	}
	postReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/extended", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /settings/extended status = %d", postRec.Code)
	}
	if be.savedHygiene.GenreAliases["dnb"] != "Drum and Bass" || be.savedHygiene.LyricsMode != "embed" || !be.savedPrefs.PreferPseudoRelease {
		t.Fatalf("round-trip lost extended settings: hygiene=%+v prefs=%+v", be.savedHygiene, be.savedPrefs)
	}

	// 3. Verify tab= preservation on handleToggleSleep and handleSavePathRules redirects.
	sleepReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/sleep", strings.NewReader("manual_sleep=1"))
	sleepReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sleepRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(sleepRec, sleepReq)
	if loc := sleepRec.Header().Get("Location"); !strings.Contains(loc, "tab=schedule") {
		t.Fatalf("handleToggleSleep redirect %q missing tab=schedule", loc)
	}

	pathReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/paths", strings.NewReader("standard_template=%7B%7BAlbumArtist%7D%7D%2F%7B%7BAlbum%7D%7D%2F%7B%7BDiscTrack%7D%7D+-+%7B%7BTitle%7D%7D&compilation_template=Various+Artists%2F%7B%7BAlbum%7D%7D%2F%7B%7BDiscTrack%7D%7D+-+%7B%7BArtist%7D%7D+-+%7B%7BTitle%7D%7D"))
	pathReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	pathRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(pathRec, pathReq)
	if loc := pathRec.Header().Get("Location"); !strings.Contains(loc, "tab=roots") {
		t.Fatalf("handleSavePathRules redirect %q missing tab=roots", loc)
	}
}
