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
