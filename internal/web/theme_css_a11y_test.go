package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoHardcodedDarkHexInTemplates(t *testing.T) {
	checks := map[string][]string{
		"import.html":         {"#111318"},
		"layout.html":         {"#111318"},
		"import_session.html": {"#13161d"},
		"release_detail.html": {"#2a3140"},
		"queue_rows.html":     {"#4f8cff"},
	}
	for name, badList := range checks {
		raw, err := os.ReadFile(filepath.Join("templates", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(raw)
		for _, bad := range badList {
			if strings.Contains(src, bad) {
				t.Errorf("%s still contains hardcoded dark-mode hex %s", name, bad)
			}
		}
	}
}

func TestResponsiveCSSAndZIndexScale(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("static", "app.css"))
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(raw)
	for _, want := range []string{
		"--z-topbar:",
		"--z-dock:",
		"--z-float:",
		"--z-sidebar:",
		"--z-menu:",
		"--z-modal:",
		"--z-toast:",
		"min-width: 680px;",
		"@media (max-width: 920px), (pointer: coarse)",
		"@media (hover: none), (max-width: 920px)",
		".player-vol-wrap { display: none; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing expected rule/token %q", want)
		}
	}
	if strings.Contains(css, ".bulk-toolbar") {
		t.Error("expected .bulk-toolbar to be retired from app.css")
	}
	dupRaw, err := os.ReadFile(filepath.Join("templates", "duplicates.html"))
	if err != nil {
		t.Fatalf("read duplicates.html: %v", err)
	}
	if strings.Contains(string(dupRaw), "bulk-toolbar") || !strings.Contains(string(dupRaw), "floating-bulk-bar") {
		t.Error("expected duplicates.html to use .floating-bulk-bar instead of .bulk-toolbar")
	}
}
