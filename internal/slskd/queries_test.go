package slskd

import (
	"slices"
	"testing"
)

func allTierQueries(tiers []SearchTier) []string {
	var out []string
	for _, t := range tiers {
		out = append(out, t.Queries...)
	}
	return out
}

func TestBuildAlbumSearchTiers_CompoundAndCJKReleases(t *testing.T) {
	cases := []struct {
		name      string
		artist    string
		album     string
		wantAnyOf []string
	}{
		{
			name:      "compound feat CJK vocaloid",
			artist:    "creaP, azuma feat. KAITO, 初音ミク, 鏡音レン",
			album:     "creazuma album",
			wantAnyOf: []string{"creaP creazuma album", "creazuma album"},
		},
		{
			name:      "feat CJK single",
			artist:    "North-T feat. 初音ミク",
			album:     "Interlude",
			wantAnyOf: []string{"North T Interlude", "Interlude"},
		},
		{
			name:      "colon artist feat CJK",
			artist:    "monaca:factory feat. 初音ミク",
			album:     "10p-tation",
			wantAnyOf: []string{"monaca factory 10p tation", "10p tation"},
		},
		{
			name:      "multi-split slash plus release",
			artist:    "Technikore / Hixxy + Technikore / Technikore + Kato",
			album:     "Please Be Good / MDMA (VIP) / Hide + Seek / Rock This Joint",
			wantAnyOf: []string{"Technikore Please Be Good"},
		},
		{
			name:      "five-artist comma ampersand",
			artist:    "Borden, Ferraro, Godin, Halo & Lopatin",
			album:     "FRKWYS, Volume 7",
			wantAnyOf: []string{"Borden FRKWYS Volume 7", "FRKWYS Volume 7"},
		},
		{
			name:      "split two-artist slash",
			artist:    "Bright Eyes / The Books",
			album:     "Too Much of a Good Thing",
			wantAnyOf: []string{"Bright Eyes Too Much of a Good Thing", "Too Much of a Good Thing"},
		},
		{
			name:      "CJK corner brackets and feat",
			artist:    "バレンタインP feat. KAITO, MEIKO, 初音ミク, 鏡音リン, 鏡音レン",
			album:     "Digital Vocals 01 「きょうも、あしたも」",
			wantAnyOf: []string{"バレンタインP Digital Vocals 01", "Digital Vocals 01 きょうも あしたも"},
		},
		{
			name:      "with and pres connectors",
			artist:    "DJ Shadow pres. Cut Chemist with Friends",
			album:     "Brainfreeze - EP",
			wantAnyOf: []string{"DJ Shadow Brainfreeze", "Brainfreeze"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tiers := BuildAlbumSearchTiers(TrackSearchContext{
				ArtistName: tc.artist,
				AlbumName:  tc.album,
			})
			got := allTierQueries(tiers)
			for _, want := range tc.wantAnyOf {
				if !slices.Contains(got, want) {
					t.Fatalf("expected query %q in tiers %v", want, got)
				}
			}
		})
	}
}
