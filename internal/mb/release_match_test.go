package mb

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestBuildReleaseSearchQuery(t *testing.T) {
	got := BuildReleaseSearchQuery(`Massive Attack`, `Mezzanine "Deluxe"`)
	want := `release:"Mezzanine \"Deluxe\"" AND artist:"Massive Attack"`
	if got != want {
		t.Fatalf("BuildReleaseSearchQuery = %q, want %q", got, want)
	}
	if gotOnly := BuildReleaseSearchQuery("", "Dummy"); gotOnly != `release:"Dummy"` {
		t.Fatalf("release-only query = %q", gotOnly)
	}
	if gotArtist := BuildArtistSearchQuery("E+E"); gotArtist != `artist:"E\+E"` {
		t.Fatalf("BuildArtistSearchQuery(E+E) = %q, want %q", gotArtist, `artist:"E\+E"`)
	}
}

func TestRankReleaseMatches(t *testing.T) {
	rels := []domain.Release{
		{MBID: "r1", Title: "Dummy", ArtistCredit: "Other Band", TrackCount: 14, Status: "Official"},
		{MBID: "r2", Title: "Dummy", ArtistCredit: "Portishead", TrackCount: 11, Status: "Official", ReleaseDate: "1994"},
		{MBID: "r3", Title: "Dummy", ArtistCredit: "Portishead", TrackCount: 6, Status: "Bootleg"},
	}
	ranked := RankReleaseMatches(rels, "Portishead", "Dummy", 11)
	if len(ranked) != 3 || ranked[0].MBID != "r2" {
		t.Fatalf("expected r2 ranked first, got %+v", ranked)
	}
}
