package app

import (
	"context"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestDiacriticArtistSearchAndCanonicalName(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)

	const bjorkMBID = "d255e018-996c-4633-9409-39b9e6372f9a"
	if err := st.Artists().UpsertArtist(ctx, bjorkMBID, "Björk", true); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	tracks := []store.ScannedTrackInput{
		{
			Path:         "/music/Bjork/Homogenic/01 - Hunter.flac",
			ArtistCredit: "Björk",
			AlbumArtist:  "Björk",
			AlbumTitle:   "Homogenic",
			TrackTitle:   "Hunter",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   255000,
			Format:       "flac",
		},
		{
			Path:         "/music/Bjork/Homogenic/02 - Joga.flac",
			ArtistCredit: "Björk",
			AlbumArtist:  "Björk",
			AlbumTitle:   "Homogenic",
			TrackTitle:   "Jóga",
			DiscNumber:   1,
			TrackNumber:  2,
			DurationMS:   305000,
			Format:       "flac",
		},
	}
	if err := st.Tracks().PersistScannedTracks(ctx, tracks); err != nil {
		t.Fatalf("PersistScannedTracks: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, tracks); err != nil {
		t.Fatalf("PersistScannedTrackMeta: %v", err)
	}
	if err := st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		t.Fatalf("RefreshLibrarySummaries: %v", err)
	}

	// 1. store.Artists().ListArtists("bjork") matches "Björk".
	matchedArtists, err := st.Artists().ListArtists(ctx, "bjork")
	if err != nil {
		t.Fatalf("ListArtists: %v", err)
	}
	if len(matchedArtists) != 1 || matchedArtists[0].Name != "Björk" {
		t.Fatalf("ListArtists(bjork) = %+v, want [Björk]", matchedArtists)
	}

	// 2. store.Artists().ListArtistsByNames([]string{"bjork"}) matches "Björk".
	byNames, err := st.Artists().ListArtistsByNames(ctx, []string{"bjork"})
	if err != nil {
		t.Fatalf("ListArtistsByNames: %v", err)
	}
	if len(byNames) != 1 || byNames[0].Name != "Björk" {
		t.Fatalf("ListArtistsByNames([bjork]) = %+v, want [Björk]", byNames)
	}

	// 3. store.Tracks().ListArtistsPage with Query="bjork" matches "Björk".
	pageRows, pageTotal, err := st.Tracks().ListArtistsPage(ctx, store.ArtistPageQuery{
		Query: "bjork",
		Sort:  "name",
		Dir:   "asc",
		Limit: 20,
	})
	if err != nil {
		t.Fatalf("ListArtistsPage: %v", err)
	}
	if pageTotal != 1 || len(pageRows) != 1 || pageRows[0].Name != "Björk" {
		t.Fatalf("ListArtistsPage(bjork) = total=%d rows=%+v, want Björk", pageTotal, pageRows)
	}

	backend := NewStoreBackend(ctx, st, nil, nil, nil)

	// 4. GetLibrary(tab="artists") matches "Björk".
	libView, err := backend.GetLibrary(ctx, LibraryQuery{Tab: "artists", Query: "bjork"})
	if err != nil {
		t.Fatalf("GetLibrary(artists): %v", err)
	}
	if len(libView.Artists) != 1 || libView.Artists[0].Name != "Björk" {
		t.Fatalf("GetLibrary(artists, bjork) = %+v, want [Björk]", libView.Artists)
	}

	// 5. GetSearch("bjork") returns "Björk" as a local artist.
	sv, err := backend.GetSearch(ctx, "bjork")
	if err != nil {
		t.Fatalf("GetSearch(bjork): %v", err)
	}
	if len(sv.LocalArtists) != 1 || sv.LocalArtists[0].Name != "Björk" {
		t.Fatalf("GetSearch(bjork).LocalArtists = %+v, want [Björk]", sv.LocalArtists)
	}

	// 6. GetLocalArtistDetail(ctx, "Bjork", false) promotes display name & PhotoURL to "Björk".
	detail, err := backend.GetLocalArtistDetail(ctx, "Bjork", false)
	if err != nil {
		t.Fatalf("GetLocalArtistDetail(Bjork): %v", err)
	}
	if detail.Artist.Name != "Björk" {
		t.Fatalf("detail.Artist.Name = %q, want %q", detail.Artist.Name, "Björk")
	}
	if !strings.Contains(detail.PhotoURL, "name=Bj%C3%B6rk") {
		t.Fatalf("detail.PhotoURL = %q, want encoded Björk", detail.PhotoURL)
	}
}

func TestCanonicalArtistNameFromTracksLocalOnly(t *testing.T) {
	tracks := []LibraryTrackRow{
		{AlbumArtist: "Bjork", ArtistCredit: "Bjork"},
		{AlbumArtist: "Björk", ArtistCredit: "Björk"},
		{AlbumArtist: "Björk", ArtistCredit: "Björk"},
	}
	got := canonicalArtistNameFromTracks("Bjork", tracks)
	if got != "Björk" {
		t.Fatalf("canonicalArtistNameFromTracks(Bjork) = %q, want %q", got, "Björk")
	}
}
