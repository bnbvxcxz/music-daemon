// Tests HTTP security headers and generic JSON ETag / 304 middleware.
package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeadersPresent(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.wrapHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "1"})
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/test", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	wantHeaders := map[string]string{
		"X-Content-Type-Options":            "nosniff",
		"X-Frame-Options":                   "SAMEORIGIN",
		"Referrer-Policy":                   "same-origin",
		"Cross-Origin-Opener-Policy":        "same-origin-allow-popups",
		"X-DNS-Prefetch-Control":            "off",
		"X-Permitted-Cross-Domain-Policies": "none",
	}
	for k, want := range wantHeaders {
		if got := rec.Header().Get(k); got != want {
			t.Fatalf("%s = %q, want %q", k, got, want)
		}
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, tok := range []string{"default-src 'self'", "img-src 'self' data: blob: https:", "media-src 'self' data: blob: https:", "object-src 'none'"} {
		if !strings.Contains(csp, tok) {
			t.Fatalf("CSP %q missing %q", csp, tok)
		}
	}
}

func TestJSONETagRoundTripAndBypass(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/data", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"hello": "world"})
	})
	mux.HandleFunc("GET /api/cookie", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "s", Value: "1"})
		writeJSON(w, http.StatusOK, map[string]string{"secret": "cookie"})
	})
	mux.HandleFunc("GET /api/nostore", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store, max-age=0")
		writeJSON(w, http.StatusOK, map[string]string{"secret": "nostore"})
	})
	h := srv.wrapHandler(mux)

	// 1. 200 -> ETag -> 304 round-trip.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/data", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("first GET status = %d, want 200", rec1.Code)
	}
	etag := rec1.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("expected quoted ETag, got %q", etag)
	}

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/data", nil)
	req2.Header.Set("If-None-Match", etag)
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status = %d, want 304", rec2.Code)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("expected empty 304 body, got %d bytes", rec2.Body.Len())
	}

	// 2. Weak ETag matching.
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/data", nil)
	req3.Header.Set("If-None-Match", "W/"+etag)
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusNotModified {
		t.Fatalf("weak If-None-Match status = %d, want 304", rec3.Code)
	}

	// 3. Set-Cookie bypass.
	recCookie := httptest.NewRecorder()
	h.ServeHTTP(recCookie, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/cookie", nil))
	if recCookie.Code != http.StatusOK || recCookie.Header().Get("ETag") != "" {
		t.Fatalf("expected Set-Cookie response to bypass ETag, code=%d etag=%q", recCookie.Code, recCookie.Header().Get("ETag"))
	}

	// 4. Cache-Control: no-store bypass.
	recNoStore := httptest.NewRecorder()
	h.ServeHTTP(recNoStore, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/nostore", nil))
	if recNoStore.Code != http.StatusOK || recNoStore.Header().Get("ETag") != "" {
		t.Fatalf("expected no-store response to bypass ETag, code=%d etag=%q", recNoStore.Code, recNoStore.Header().Get("ETag"))
	}
}
