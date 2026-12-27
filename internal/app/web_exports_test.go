package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxySubsonicTrackStream(t *testing.T) {
	var evilHit bool
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		evilHit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer evil.Close()

	var redirectToEvil bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/search3":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"s1","title":"Demo"}]}}}`))
		case "/rest/stream":
			if redirectToEvil {
				http.Redirect(w, r, evil.URL+"/secret", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "audio/flac")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("flac-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dc := DownloaderConfig{SubsonicURL: srv.URL, SubsonicUser: "u", SubsonicPass: "p"}

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream", nil)
	if !ProxySubsonicTrackStream(rec, req, dc, "Demo") {
		t.Fatal("expected ProxySubsonicTrackStream to succeed for local subsonic server")
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "flac-bytes" {
		t.Fatalf("unexpected response: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "audio/flac" {
		t.Fatalf("expected Content-Type audio/flac, got %q", rec.Header().Get("Content-Type"))
	}

	redirectToEvil = true
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream", nil)
	if ProxySubsonicTrackStream(rec2, req2, dc, "Demo") {
		t.Fatal("expected cross-host redirect to be blocked")
	}
	if evilHit {
		t.Fatal("cross-host redirect target should not have been contacted")
	}
}
