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

func TestAccessibilityDialogsAndNoNativePrompts(t *testing.T) {
	layoutRaw, err := os.ReadFile(filepath.Join("templates", "layout.html"))
	if err != nil {
		t.Fatalf("read layout.html: %v", err)
	}
	layout := string(layoutRaw)
	for _, want := range []string{
		`id="cover-dropzone" class="dropzone cover-drop-240" tabindex="0" role="button"`,
		`aria-labelledby="cover-modal-title"`,
		`aria-labelledby="edit-track-modal-title"`,
		`aria-labelledby="edit-album-heading"`,
		`id="md-confirm-modal"`,
		`id="md-shortcuts-modal"`,
	} {
		if !strings.Contains(layout, want) {
			t.Errorf("layout.html missing %q", want)
		}
	}

	for _, jsName := range []string{"modals_context.js", "modals_tags.js"} {
		raw, rErr := os.ReadFile(filepath.Join("static", jsName))
		if rErr != nil {
			t.Fatalf("read %s: %v", jsName, rErr)
		}
		src := string(raw)
		for _, bad := range []string{"window.confirm(", "window.prompt(", "alert("} {
			if strings.Contains(src, bad) {
				t.Errorf("%s still contains native dialog %q", jsName, bad)
			}
		}
	}

	qRaw, err := os.ReadFile(filepath.Join("templates", "queue_rows.html"))
	if err != nil {
		t.Fatalf("read queue_rows.html: %v", err)
	}
	if !strings.Contains(string(qRaw), "Removed item from queue") {
		t.Error("queue_rows.html missing toast notification on inline delete")
	}
}
