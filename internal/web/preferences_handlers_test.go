package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

type prefsTestBackend struct {
	*fakeWebBackend
	prefs map[string]UserPreferences
}

func (b *prefsTestBackend) GetUserPreferences(_ context.Context, username string) (UserPreferences, error) {
	return b.prefs[username], nil
}

func (b *prefsTestBackend) SaveUserPreferences(_ context.Context, username string, prefs UserPreferences) error {
	if b.prefs == nil {
		b.prefs = map[string]UserPreferences{}
	}
	b.prefs[username] = prefs
	return nil
}

func TestUserPreferencesSyncAndFallback(t *testing.T) {
	// 1. Auth disabled -> fallback (authenticated: false, saved: false).
	fb := &prefsTestBackend{fakeWebBackend: &fakeWebBackend{}}
	srvNoAuth, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srvNoAuth.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/preferences", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authenticated":false`) {
		t.Fatalf("GET /api/preferences without auth = %d %s", rec.Code, rec.Body.String())
	}

	// 2. Auth enabled -> persists & merges partial patches, sanitizes invalid tokens.
	srvAuth, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	srvAuth.auth = NewAuthManager(true)
	if _, err := srvAuth.auth.CompleteSetup("alice", "secret123"); err != nil {
		t.Fatalf("CompleteSetup: %v", err)
	}
	// Login as alice to get session cookie.
	loginReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader("username=alice&password=secret123"))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login = %d", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()

	// Save theme preset + custom token (including one invalid injection attempt).
	p1 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/preferences", strings.NewReader(`{"theme_mode":"dark","theme_preset":"nord","theme_custom":{"--accent":"#88c0d0","--bad":"red","--bg":"javascript:alert(1)"}}`))
	p1.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		p1.AddCookie(c)
	}
	r1 := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(r1, p1)
	if r1.Code != http.StatusOK || !strings.Contains(r1.Body.String(), `"saved":true`) {
		t.Fatalf("POST /api/preferences #1 = %d %s", r1.Code, r1.Body.String())
	}

	// Partial patch: update density and search_scope without losing theme_preset.
	p2 := httptest.NewRequestWithContext(context.Background(), http.MethodPut, "/api/preferences", strings.NewReader(`{"density":"compact","search_scope":"mbz"}`))
	p2.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		p2.AddCookie(c)
	}
	r2 := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(r2, p2)
	if r2.Code != http.StatusOK {
		t.Fatalf("PUT /api/preferences #2 = %d %s", r2.Code, r2.Body.String())
	}

	var got struct {
		Authenticated bool                `json:"authenticated"`
		Preferences   app.UserPreferences `json:"preferences"`
	}
	gReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/preferences", nil)
	for _, c := range cookies {
		gReq.AddCookie(c)
	}
	gRec := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(gRec, gReq)
	if err := json.Unmarshal(gRec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET /api/preferences: %v", err)
	}
	if !got.Authenticated || got.Preferences.ThemePreset != "nord" || got.Preferences.Density != "compact" || got.Preferences.SearchScope != "mbz" {
		t.Fatalf("unexpected merged preferences: %+v", got)
	}
	if got.Preferences.ThemeCustom["--accent"] != "#88c0d0" || got.Preferences.ThemeCustom["--bad"] != "" || got.Preferences.ThemeCustom["--bg"] != "" {
		t.Fatalf("unexpected sanitized ThemeCustom: %+v", got.Preferences.ThemeCustom)
	}

	// SSR page render hydrates data-auth-user and __MD_USER_PREFS__.
	pageReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=appearance", nil)
	for _, c := range cookies {
		pageReq.AddCookie(c)
	}
	pageRec := httptest.NewRecorder()
	srvAuth.Handler().ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=appearance = %d", pageRec.Code)
	}
	body := pageRec.Body.String()
	if !strings.Contains(body, `data-auth-user="alice"`) || !strings.Contains(body, `data-density="compact"`) || !strings.Contains(body, `__MD_USER_PREFS__`) {
		t.Fatalf("expected SSR hydration of auth user, density, and __MD_USER_PREFS__")
	}
}
