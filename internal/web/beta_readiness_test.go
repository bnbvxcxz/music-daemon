package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthzDetailAndSecurityHeaders(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. /healthz?detail=1 returns structured runtime diagnostics.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz?detail=1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz?detail=1 = %d, want 200", rec.Code)
	}
	var detail map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode /healthz?detail=1: %v", err)
	}
	for _, key := range []string{"status", "uptime", "goroutines", "heap_alloc_mb", "open_circuits"} {
		if _, ok := detail[key]; !ok {
			t.Fatalf("expected key %q in /healthz?detail=1 payload, got %+v", key, detail)
		}
	}

	// 2. Security headers on HTML pages.
	pageReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	pageRec := httptest.NewRecorder()
	h.ServeHTTP(pageRec, pageReq)
	if got := pageRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := pageRec.Header().Get("X-Frame-Options"); got != "DENY" && got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options = %q, want DENY or SAMEORIGIN", got)
	}

	// 3. CSRF middleware blocks cross-site Sec-Fetch-Site and Origin: null on POST.
	for _, tc := range []struct {
		name   string
		hdrKey string
		hdrVal string
	}{
		{"cross-site", "Sec-Fetch-Site", "cross-site"},
		{"null-origin", "Origin", "null"},
	} {
		csrfReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/clear", strings.NewReader(""))
		csrfReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		csrfReq.Header.Set(tc.hdrKey, tc.hdrVal)
		csrfRec := httptest.NewRecorder()
		h.ServeHTTP(csrfRec, csrfReq)
		if csrfRec.Code != http.StatusForbidden {
			t.Fatalf("%s CSRF POST status = %d, want 403", tc.name, csrfRec.Code)
		}
	}
}
