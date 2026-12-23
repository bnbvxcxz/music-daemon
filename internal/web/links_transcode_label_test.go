package web

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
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
