package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStatusFooterBuildVersion(t *testing.T) {
	fullSHA := "00480d2abcdef1234567890abcdef1234567890a"

	t.Run("tagged release", func(t *testing.T) {
		srv, err := NewServer(&fakeWebBackend{}, nil)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		srv.SetBuildInfo("v0.9.4", fullSHA)

		for _, path := range []string{"/library", "/status/footer"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", path, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `class="muted footer-build-version"`) {
				t.Fatalf("GET %s missing footer-build-version span", path)
			}
			if !strings.Contains(body, `title="`+fullSHA+`"`) {
				t.Fatalf("GET %s missing full commit tooltip %q", path, fullSHA)
			}
			if !strings.Contains(body, `>v0.9.4</span>`) {
				t.Fatalf("GET %s expected tagged version v0.9.4 in footer", path)
			}
		}
	})

	t.Run("untagged main build", func(t *testing.T) {
		srv, err := NewServer(&fakeWebBackend{}, nil)
		if err != nil {
			t.Fatalf("NewServer: %v", err)
		}
		srv.SetBuildInfo("dev", fullSHA)

		for _, path := range []string{"/library", "/status/footer"} {
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", path, rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `title="`+fullSHA+`"`) {
				t.Fatalf("GET %s missing full commit tooltip %q", path, fullSHA)
			}
			if !strings.Contains(body, `>main@00480d2</span>`) {
				t.Fatalf("GET %s expected main@00480d2 in footer, got snippet missing it", path)
			}
		}
	})
}
