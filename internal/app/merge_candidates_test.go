package app

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestGroupAlbumMergeCandidates(t *testing.T) {
	relMBID := "11111111-1111-4111-8111-111111111111"
	relMBID2 := "22222222-2222-4222-8222-222222222222"
	rows := []store.AlbumPageRow{
		// 1. Matching Release MBID across two local folders
		{FirstTrackID: 1, FirstTrackPath: "/music/A/Album One/01.flac", ReleaseMBID: relMBID, AlbumArtist: "Artist A", Title: "Album One", TrackCount: 5},
		{FirstTrackID: 2, FirstTrackPath: "/music/A/Album One (Copy)/01.flac", ReleaseMBID: relMBID, AlbumArtist: "Artist A", Title: "Album One", TrackCount: 5},
		// 2. Split multi-disc folders
		{FirstTrackID: 3, FirstTrackPath: "/music/B/Double Disc 1/01.flac", AlbumArtist: "Artist B", Title: "Double (Disc 1)", TrackCount: 10},
		{FirstTrackID: 4, FirstTrackPath: "/music/B/Double Disc 2/01.flac", AlbumArtist: "Artist B", Title: "Double (Disc 2)", TrackCount: 10},
		// 3. Mixed matched + unmatched editions
		{FirstTrackID: 5, FirstTrackPath: "/music/C/Mixed/01.flac", ReleaseMBID: relMBID2, AlbumArtist: "Artist C", Title: "Mixed Album", TrackCount: 8},
		{FirstTrackID: 6, FirstTrackPath: "/music/C/Mixed Unmatched/01.mp3", ReleaseMBID: "", AlbumArtist: "Artist C", Title: "Mixed Album", TrackCount: 8},
		// 4. Singleton (should not be grouped)
		{FirstTrackID: 7, FirstTrackPath: "/music/D/Solo/01.flac", AlbumArtist: "Artist D", Title: "Solo", TrackCount: 9},
	}

	groups := GroupAlbumMergeCandidates(rows)
	if len(groups) != 3 {
		t.Fatalf("expected 3 merge candidate groups, got %d: %+v", len(groups), groups)
	}
	byReason := make(map[string]MergeCandidateGroup, len(groups))
	for _, g := range groups {
		byReason[g.Reason] = g
	}
	if g, ok := byReason["Matching Release MBID"]; !ok || len(g.Albums) != 2 || g.SuggestedMBID != relMBID {
		t.Fatalf("expected Matching Release MBID group, got %+v", byReason)
	}
	if g, ok := byReason["Split Multi-Disc"]; !ok || len(g.Albums) != 2 || !g.AutoDiscs || g.SuggestedTitle != "Double" || g.TotalTracks != 20 || g.TotalDiscs != 2 {
		t.Fatalf("expected Split Multi-Disc group with AutoDiscs=true, TotalTracks=20, TotalDiscs=2, got %+v", g)
	}
	if g, ok := byReason["Mixed Matched & Unmatched"]; !ok || len(g.Albums) != 2 || g.SuggestedMBID != relMBID2 || !g.HasMatched || !g.HasUnmatched || !g.PreferPreview || g.TotalTracks != 16 {
		t.Fatalf("expected Mixed Matched & Unmatched group with PreferPreview=true, got %+v", g)
	}
}
