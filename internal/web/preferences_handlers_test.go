package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUserPreferencesFallback(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/preferences", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authenticated":false`) {
		t.Fatalf("GET /api/preferences = %d %s", rec.Code, rec.Body.String())
	}

	postReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/preferences", strings.NewReader(`{"theme_mode":"dark"}`))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK || !strings.Contains(postRec.Body.String(), `"saved":false`) {
		t.Fatalf("POST /api/preferences = %d %s", postRec.Code, postRec.Body.String())
	}
}
