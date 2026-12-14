package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

func TestNeedsBrowserTranscode(t *testing.T) {
	for _, p := range []string{"/music/a.alac", "/music/b.APE", "/music/c.dsf", "/music/d.wma"} {
		if !needsBrowserTranscode(p) {
			t.Fatalf("expected needsBrowserTranscode(%q) = true", p)
		}
	}
	for _, p := range []string{"/music/a.flac", "/music/b.mp3", "/music/c.opus", "/music/d.m4a"} {
		if needsBrowserTranscode(p) {
			t.Fatalf("expected needsBrowserTranscode(%q) = false", p)
		}
	}
}

func TestTrustedProxyActorMiddleware(t *testing.T) {
	fb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetTrustedProxyHeader("X-Forwarded-User")

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-User", "alice")
	if got := srv.resolveActor(req); got != "alice" {
		t.Fatalf("resolveActor = %q, want alice", got)
	}
	untrusted := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil)
	untrusted.RemoteAddr = "203.0.113.5:1234"
	untrusted.Header.Set("X-Forwarded-User", "mallory")
	if got := srv.resolveActor(untrusted); got != "" {
		t.Fatalf("expected untrusted proxy header to be ignored, got %q", got)
	}
	ctx := domain.WithActor(context.Background(), "alice")
	if got := domain.ActorFromContext(ctx); got != "alice" {
		t.Fatalf("ActorFromContext = %q, want alice", got)
	}
}

func TestFilterAndSortLabelView(t *testing.T) {
	v := LabelView{
		MBID: "22222222-2222-4222-8222-222222222222",
		Name: "Warp Records",
		Links: []mb.ExternalLink{
			{Label: "Official Site", URL: "https://warp.net"},
		},
		Releases: []LabelReleaseRow{
			{MBID: "a", Title: "Zeta", PrimaryType: "Album", ReleaseDate: "2020-01-01"},
			{MBID: "b", Title: "Alpha", PrimaryType: "Single", ReleaseDate: "2024-01-01"},
		},
	}
	filtered := app.FilterAndSortLabelView(v, "Album", "title")
	if len(filtered.Releases) != 1 || filtered.Releases[0].Title != "Zeta" {
		t.Fatalf("unexpected filtered label releases: %+v", filtered.Releases)
	}
	sorted := app.FilterAndSortLabelView(v, "", "title")
	if len(sorted.Releases) != 2 || sorted.Releases[0].Title != "Alpha" {
		t.Fatalf("unexpected sorted label releases: %+v", sorted.Releases)
	}
}
