package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestBuiltinThemePresetsRegistryAndSettingsRender(t *testing.T) {
	hexRe := regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	presets := BuiltinThemePresets()
	if len(presets) < 8 {
		t.Fatalf("expected >= 8 built-in theme presets, got %d", len(presets))
	}

	seen := map[string]bool{}
	for _, p := range presets {
		if p.Key == "" || seen[p.Key] {
			t.Fatalf("invalid or duplicate preset key %q", p.Key)
		}
		seen[p.Key] = true
		if p.Mode != "any" && p.Mode != "dark" && p.Mode != "light" {
			t.Fatalf("preset %q has invalid mode %q", p.Key, p.Mode)
		}
		if !IsValidThemePreset(p.Key) {
			t.Fatalf("IsValidThemePreset(%q) = false", p.Key)
		}
		if p.Key != "default" {
			for _, k := range ThemeTokenKeys {
				v, ok := p.Tokens[k]
				if !ok || !hexRe.MatchString(v) {
					t.Fatalf("preset %q missing or invalid token %s=%q", p.Key, k, v)
				}
			}
		}
	}
	if !IsValidThemePreset("custom") || IsValidThemePreset("nonexistent") {
		t.Fatal("unexpected IsValidThemePreset behavior for custom/nonexistent")
	}

	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=appearance", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=appearance = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, p := range presets {
		if !strings.Contains(body, `data-preset="`+p.Key+`"`) {
			t.Fatalf("expected preset button %q in settings_appearance HTML", p.Key)
		}
	}
}
