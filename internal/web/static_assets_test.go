package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestStaticPlaceholderAndTemplateAssetsReturn200(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Collect all /static/<file> references in templates.
	staticRefRe := regexp.MustCompile(`/static/[A-Za-z0-9._-]+`)
	seen := map[string]bool{
		"/static/placeholder.svg": true,
	}
	tplFiles, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	for _, f := range tplFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, m := range staticRefRe.FindAllString(string(b), -1) {
			seen[m] = true
		}
	}

	for path := range seen {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", path, rec.Code)
			continue
		}
		if strings.HasSuffix(path, ".svg") && !strings.Contains(rec.Header().Get("Content-Type"), "svg") {
			t.Errorf("GET %s Content-Type = %q, want svg", path, rec.Header().Get("Content-Type"))
		}
	}
}
