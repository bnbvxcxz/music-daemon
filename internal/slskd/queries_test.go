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
		{
			name:      "lowercase x six-artist collab",
			artist:    "moto x Tacxin x Facy x Tek lintowe x Ant x Zero",
			album:     "Wii",
			wantAnyOf: []string{"moto Wii"},
		},
		{
			name:      "uppercase X collab",
			artist:    "Lamianaga X Yabujin",
			album:     "PANDEMONIUM EXODUS",
			wantAnyOf: []string{"Lamianaga PANDEMONIUM EXODUS", "PANDEMONIUM EXODUS"},
		},
		{
			name:      "CJK multiply sign and slash album",
			artist:    "暁Records×Liz Triangle",
			album:     "First Memory/Next Memory",
			wantAnyOf: []string{"暁Records First Memory", "First Memory Next Memory"},
		},
		{
			name:      "CJK full-width plus",
			artist:    "ツジコノリコ＋竹村延和",
			album:     "EAST FACING BALCONY",
			wantAnyOf: []string{"ツジコノリコ EAST FACING BALCONY", "EAST FACING BALCONY"},
		},
		{
			name:      "w/ connector with quoted album",
			artist:    "Deer park w/ Tek lintowe",
			album:     `"encroachment"`,
			wantAnyOf: []string{"Deer park encroachment", "encroachment"},
		},
		{
			name:      "w/ connector lowercase",
			artist:    "feardorian w/ tek lintowe",
			album:     "like ayumu did it",
			wantAnyOf: []string{"feardorian like ayumu did it", "like ayumu did it"},
		},
		{
			name:      "vs. with CJK EP suffix",
			artist:    "DJ SHARPNEL vs. M-Project",
			album:     "猛虎EP",
			wantAnyOf: []string{"DJ SHARPNEL 猛虎"},
		},
		{
			name:      "meets connector",
			artist:    "Busdriver meets Daedelus",
			album:     "Live Airplane Food",
			wantAnyOf: []string{"Busdriver Live Airplane Food", "Live Airplane Food"},
		},
		{
			name:      "loves connector CJK",
			artist:    "デP loves 初音ミク",
			album:     "股関節脱臼",
			wantAnyOf: []string{"デP 股関節脱臼", "股関節脱臼"},
		},
		{
			name:      "feat dot no space before CJK",
			artist:    "Nem feat.初音ミク、鏡音リン、鏡音レン、GUMI、MAYU",
			album:     "ボクとキミとの時間旅行",
			wantAnyOf: []string{"Nem ボクとキミとの時間旅行", "ボクとキミとの時間旅行"},
		},
		{
			name:      "smart quotes CJK album",
			artist:    "メルクマールメルマール",
			album:     "”キャッコいい” from TOKYO",
			wantAnyOf: []string{"メルクマールメルマール キャッコいい from TOKYO", "キャッコいい from TOKYO"},
		},
		{
			name:      "middle dot comma feat CJK",
			artist:    "Joker・Weidinger, Reiche feat. 初音ミク, 鏡音レン, 鏡音リン",
			album:     "にちようびのヨーグルト",
			wantAnyOf: []string{"Joker にちようびのヨーグルト", "にちようびのヨーグルト"},
		},
		{
			name:      "tilde subtitle wrapper stripped in core_album",
			artist:    "IOSYS",
			album:     "Anime House Project ~神曲ぶちage↑mix Zero~",
			wantAnyOf: []string{"IOSYS Anime House Project"},
		},
		{
			name:      "diacritic folded fallback",
			artist:    "James Ferraro",
			album:     "WĒNQUÁN",
			wantAnyOf: []string{"James Ferraro WĒNQUÁN", "james ferraro wenquan"},
		},
		{
			name:      "diacritic folded core album fallback with edition suffix",
			artist:    "James Ferraro",
			album:     "WĒNQUÁN (Deluxe Edition)",
			wantAnyOf: []string{"James Ferraro WĒNQUÁN", "james ferraro wenquan deluxe edition", "james ferraro wenquan"},
		},
		{
			name:      "trailing periods stripped",
			artist:    "tipToe.",
			album:     "fancyBranch.",
			wantAnyOf: []string{"tipToe fancyBranch"},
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

func TestNormalizeFallbackTermAndTiers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "feat clause", in: "DECO*27 feat. Hatsune Miku", want: "DECO 27"},
		{name: "ft clause", in: "PinocchioP ft. Miku", want: "PinocchioP"},
		{name: "trailing parens and brackets", in: "Ghost Rule (Remastered) [Vocaloid Ver.]", want: "Ghost Rule"},
		{name: "slash alternate", in: "World is Mine / ワールドイズマイン", want: "World is Mine"},
		{name: "duplicate dash prefix", in: "Kikuo - Kikuo - Aishite Aishite Aishite", want: "Kikuo Aishite Aishite Aishite"},
		{name: "combined vocaloid style", in: "ryo - ryo - Melt feat. Hatsune Miku (2024 Mix) / メルト", want: "ryo Melt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeFallbackTerm(tc.in); got != tc.want {
				t.Fatalf("NormalizeFallbackTerm(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Primary query stays first; normalized fallback is added only after primary.
	tiers := BuildAlbumSearchTiers(TrackSearchContext{
		ArtistName: "DECO*27 feat. Hatsune Miku",
		AlbumName:  "DECO*27 - Ghost (Deluxe Edition) / ゴースト",
	})
	if len(tiers) < 2 {
		t.Fatalf("expected primary + fallback tiers, got %+v", tiers)
	}
	if tiers[0].Name != "base_album" {
		t.Fatalf("expected primary tier first (base_album), got %q", tiers[0].Name)
	}
	got := allTierQueries(tiers)
	wantFallback := "DECO 27 Ghost"
	if !slices.Contains(got, wantFallback) {
		t.Fatalf("expected fallback query %q in %v", wantFallback, got)
	}

	// Track search tiers also keep primary first and include normalized fallback.
	trackTiers := BuildTrackSearchTiers(TrackSearchContext{
		ArtistName: "PinocchioP ft. Hatsune Miku",
		TrackName:  "PinocchioP - God-ish (Extended) / 神っぽいな",
	})
	if len(trackTiers) == 0 || trackTiers[0].Name == "normalized_track_fallback" {
		t.Fatalf("expected primary track tier before normalized fallback, got %+v", trackTiers)
	}
	gotTrack := allTierQueries(trackTiers)
	if !slices.Contains(gotTrack, "PinocchioP God ish") {
		t.Fatalf("expected normalized track fallback %q in %v", "PinocchioP God ish", gotTrack)
	}

	// Real Vocaloid / Japanese punctuation failures from live logs.
	liveCases := []struct {
		name   string
		artist string
		title  string
		want   string
	}{
		{
			name:   "comma separated collaborator list",
			artist: "かふぇり, V.C., だし巻く, 大だるみ feat. 初音ミク",
			title:  "みっくはいる",
			want:   "かふぇり みっくはいる",
		},
		{
			name:   "full-width slash in title",
			artist: "ナノウ feat. 初音ミク & メグッポイド",
			title:  "ハロ／ハワユ",
			want:   "ナノウ ハロ ハワユ",
		},
		{
			name:   "rental edition suffix",
			artist: "livetune feat. 初音ミク",
			title:  "Tell Your World (TSUTAYA Only Rental Single)",
			want:   "livetune Tell Your World",
		},
		{
			name:   "remix parenthetical suffix",
			artist: "粒子P feat. 初音ミク",
			title:  "Electric Angel (Aerial Flow remix)",
			want:   "粒子P Electric Angel",
		},
	}
	for _, tc := range liveCases {
		t.Run(tc.name, func(t *testing.T) {
			tiers := BuildTrackSearchTiers(TrackSearchContext{ArtistName: tc.artist, TrackName: tc.title})
			if len(tiers) == 0 || tiers[0].Name == "normalized_track_fallback" {
				t.Fatalf("expected primary track tier before normalized fallback, got %+v", tiers)
			}
			got := allTierQueries(tiers)
			if !slices.Contains(got, tc.want) {
				t.Fatalf("expected fallback query %q in %v", tc.want, got)
			}
		})
	}
}
