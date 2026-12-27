package matcher

import (
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestNormalizeAndAudioAllowlist(t *testing.T) {
	t.Run("audio extension allowlist", func(t *testing.T) {
		paths := []string{
			"01 Track.flac",
			"02 Track.opus",
			"03 Track.ogg",
			"04 Track.mp3",
			"05 Track.m4a",
			"06 Track.wav",
			"07 Track.alac",
			"album.cue",
			"rip.log",
			"playlist.m3u",
			"info.nfo",
			"cover.jpg",
		}
		got := FilterAudioFiles(paths)
		if len(got) != 7 {
			t.Fatalf("FilterAudioFiles kept %d files, want 7: %v", len(got), got)
		}
	})

	t.Run("NFKC compatibility and punctuation", func(t *testing.T) {
		cases := []struct {
			in   string
			want string
		}{
			{"Ｈｅｌｌｏ　Ｗｏｒｌｄ！", "hello world"},
			{"Hoppípolla", "hoppipolla"},
			{"か\u3099み", "がみ"},
			{"Мои\u0306", "мой"},
			{"AC/DC", "ac dc"},
			{"  --Foo: Bar--  ", "foo bar"},
		}
		for _, tc := range cases {
			if got := NormalizeText(tc.in); got != tc.want {
				t.Errorf("NormalizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})
}

func TestDistinctNonLatinTitlesRejected(t *testing.T) {
	cases := []struct {
		expected string
		offered  string
	}{
		{"時", "詩"},
		{"愛", "哀"},
		{"Мой", "Мои"},
		{"かみ", "がみ"},
		{"Мой любимый город", "Мои любимый город"},
		{"Song がみ", "Song かみ"},
		{"कि", "की"},
		{"時", "shi"},
		{"shi", "時"},
	}

	for _, tc := range cases {
		t.Run(tc.expected+"/"+tc.offered, func(t *testing.T) {
			req := TrackRequest{
				Title:         tc.expected,
				Artists:       []string{"X"},
				DurationMS:    200000,
				RecordingMBID: "ff339055-7335-4a88-8377-55e41514beb0",
			}
			cand := Candidate{
				Title:         tc.offered,
				Artists:       []string{"X"},
				DurationMS:    200000,
				RecordingMBID: req.RecordingMBID,
			}
			if got := DecideRecording(req, []Candidate{cand}, DefaultPolicy).Decision; got != DecisionSkip {
				t.Fatalf("DecideRecording = %q, want skip", got)
			}
			if got := VerifyDownloadedRecording(req, cand, DefaultPolicy).Decision; got != VerifyNoMatch {
				t.Fatalf("VerifyDownloadedRecording = %q, want no_match", got)
			}
			withFn := cand
			withFn.Title = tc.expected
			withFn.FileNameTitle = tc.offered
			if got := VerifyDownloadedRecording(req, withFn, DefaultPolicy).Decision; got != VerifyNoMatch {
				t.Fatalf("VerifyDownloadedRecording(filename) = %q, want no_match", got)
			}
			missingTag := cand
			missingTag.Title = ""
			missingTag.FileNameTitle = tc.offered
			if got := VerifyDownloadedRecording(req, missingTag, DefaultPolicy).Decision; got != VerifyNoMatch {
				t.Fatalf("VerifyDownloadedRecording(missing tag) = %q, want no_match", got)
			}
		})
	}
}

func TestScriptSafeCanonicalEquivalents(t *testing.T) {
	cases := []struct {
		expected string
		offered  string
	}{
		{"Мой", "Мои\u0306"},
		{"がみ", "か\u3099み"},
		{"Song がみ", "Song か\u3099み"},
		{"Hoppípolla", "Hoppipolla"},
		{"時", "時 - Remastered 2011"},
		{"がみ - Radio Edit", "がみ (Radio Edit)"},
		{"Razorback - Original Mix", "Razorback"},
		{"Razorback - Original Mix", "Razorback (Original Mix)"},
		{"Commies - Avalon & Laughing Buddha Remix", "Commies (Avalon & Laughing Buddha Remix)"},
		{"कि", "कि"},
	}

	for _, tc := range cases {
		t.Run(tc.expected+"/"+tc.offered, func(t *testing.T) {
			req := TrackRequest{Title: tc.expected, Artists: []string{"X"}, DurationMS: 200000}
			cand := Candidate{Title: tc.offered, Artists: []string{"X"}, DurationMS: 200000}
			if got := DecideRecording(req, []Candidate{cand}, DefaultPolicy).Decision; got != DecisionSelectable {
				t.Fatalf("DecideRecording = %q, want selectable", got)
			}
			if got := VerifyDownloadedRecording(req, cand, DefaultPolicy).Decision; got != VerifyMatched {
				t.Fatalf("VerifyDownloadedRecording = %q, want matched", got)
			}
		})
	}
}

func TestOversizedTitleGuard(t *testing.T) {
	longTitle := strings.Repeat("Song ", 110)
	req := TrackRequest{Title: longTitle, Artists: []string{"The Band"}, DurationMS: 180000}
	cand := Candidate{Title: longTitle, Artists: []string{"The Band"}, DurationMS: 180000}
	if got := DecideRecording(req, []Candidate{cand}, DefaultPolicy).Decision; got != DecisionSkip {
		t.Fatalf("DecideRecording(oversized) = %q, want skip", got)
	}
}

func TestPseudoReleaseAliasesMatch(t *testing.T) {
	rel := domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		Title:        "THE BOOK",
		ArtistCredit: "YOASOBI",
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:    1,
				Position:      1,
				RecordingMBID: "22222222-2222-4222-8222-222222222222",
				Title:         "夜に駆ける",
				Aliases:       []string{"Yoru ni Kakeru", "Racing into the Night"},
				DurationMS:    261000,
			},
		},
	}
	req := RequestFromManifest(rel, rel.Tracks[0])

	for _, alias := range []string{"Yoru ni Kakeru", "Racing into the Night", "夜に駆ける"} {
		cand := Candidate{Title: alias, Artists: []string{"YOASOBI"}, DurationMS: 261000}
		res := DecideRecording(req, []Candidate{cand}, DefaultPolicy)
		if res.Decision != DecisionSelectable {
			t.Fatalf("alias %q: Decision = %q, want selectable (contras=%v)", alias, res.Decision, res.Candidates[0].Contradictions)
		}
	}
}

func TestParseListingTitle(t *testing.T) {
	titleCases := []struct {
		path  string
		title string
		track int
	}{
		{"01 Sexy Boy.flac", "Sexy Boy", 1},
		{"1-02 - Orfeo ed Euridice: Melodie.flac", "Orfeo ed Euridice: Melodie", 2},
		{"1-02 Song.flac", "Song", 2},
		{"Evil Genius - CD1 - 01 Off the Boat.flac", "Off the Boat", 1},
		{"[1.03] Moscow Olympics.flac", "Moscow Olympics", 3},
		{"Grateful Dead - 01 - Estimated Prophet.flac", "Estimated Prophet", 1},
		{"Lost Horizons (01).flac", "Lost Horizons", 1},
		{"06.flac", "", 6},
		{"Track 01.flac", "Track 01", 1},
		{"Track07.mp3", "Track07", 7},
		{"Audio Track 12.flac", "Audio Track 12", 12},
		{"Track Star.flac", "Track Star", 0},
	}
	for _, tc := range titleCases {
		got := ParseListingTitle(tc.path, "")
		if got.Title != tc.title || got.TrackNumber != tc.track {
			t.Errorf("ParseListingTitle(%q) = {Title:%q Track:%d}, want {%q %d}", tc.path, got.Title, got.TrackNumber, tc.title, tc.track)
		}
	}

	discCases := []struct {
		path  string
		album string
		disc  int
	}{
		{"2-05 Song.flac", "", 2},
		{"Evil Genius - CD2 - 01 Off the Boat.flac", "", 2},
		{"[3.01] Song.flac", "", 3},
		{"Album/CD 2/01 Song.flac", "", 2},
		{"Album/Disc 02/07.flac", "", 2},
		{"Album/01 Song.flac", "", 0},
		{"Album/CD 2 - Live/01 Song.flac", "", 2},
		{"Album/Disc Two/01 Song.flac", "", 2},
		{"Album/CD1 [FLAC]/01 Song.flac", "", 1},
		{"Album/Disc 1 - Dawn to Dusk/01 Song.flac", "", 1},
		{"Album/Discovery/01 Song.flac", "", 0},
		{"Album/Disco 2000/01 Song.flac", "", 0},
		{"Album (2LP)/LP 2/01 Song.flac", "", 2},
		{"Album (3LP)/LP2/D6. Song.mp3", "", 2},
		{"Album (2LP)/LP 2 - Side C/01 Song.flac", "", 2},
		{"Ratatat/LP4 [FLAC]/01 Bilar.flac", "LP4", 0},
		{"Liam Payne/LP1 (2019)/01 Strip That Down.flac", "LP1", 0},
		{"Ratatat/LP4/01 Bilar.mp3", "LP3", 4},
		{"Ratatat/LP4 - Other Album/01 Bilar.flac", "LP4", 4},
	}
	for _, tc := range discCases {
		got := ParseListingTitle(tc.path, tc.album)
		if got.DiscNumber != tc.disc {
			t.Errorf("ParseListingTitle(%q, %q).DiscNumber = %d, want %d", tc.path, tc.album, got.DiscNumber, tc.disc)
		}
	}
}

func TestVariantsAndContradictions(t *testing.T) {
	baseReq := TrackRequest{
		Title:         "Hoppípolla",
		Artists:       []string{"Sigur Rós"},
		DurationMS:    275000,
		RecordingMBID: "cc82ee93-62b1-4424-8ea0-a24d775161e5",
	}

	t.Run("mbid, variant, and duration contradictions", func(t *testing.T) {
		cases := []Candidate{
			{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 275000, RecordingMBID: "d0941e68-da8f-4815-8ff8-6a61fc59f7c5"},
			{Title: "Hoppipolla (Live)", Artists: []string{"Sigur Ros"}, DurationMS: 275000},
			{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 320000},
			{Title: "Hoppipolla (Extended Mix)", Artists: []string{"Sigur Ros"}, DurationMS: 275000},
			{Title: "Hoppipolla", Artists: []string{"Other Band"}, DurationMS: 275000},
		}
		for i, c := range cases {
			res := DecideRecording(baseReq, []Candidate{c}, DefaultPolicy)
			if res.Decision != DecisionSkip || len(res.Candidates[0].Contradictions) == 0 {
				t.Errorf("case %d: Decision=%q Contradictions=%v, want skip with contradictions", i, res.Decision, res.Candidates[0].Contradictions)
			}
		}
	})

	t.Run("remix credit and version suffixes", func(t *testing.T) {
		cases := []struct {
			expected string
			offered  string
		}{
			{"Song", "Song (Wembley 1986 Live)"},
			{"Song", "Song - BBC Session Live"},
			{"Song", "Song (Dub Mix)"},
			{"Song", "Song (Rough Mix)"},
			{"Song (Dub Mix)", "Song (Rough Mix)"},
			{"Commies (Avalon Remix)", "Commies (Laughing Buddha Remix)"},
		}
		for _, tc := range cases {
			req := TrackRequest{Title: tc.expected, Artists: []string{"X"}, DurationMS: 200000}
			cand := Candidate{Title: tc.offered, Artists: []string{"X"}, DurationMS: 200000}
			if got := DecideRecording(req, []Candidate{cand}, DefaultPolicy).Decision; got != DecisionSkip {
				t.Errorf("%q vs %q: DecideRecording=%q, want skip", tc.expected, tc.offered, got)
			}
			if got := VerifyDownloadedRecording(req, cand, DefaultPolicy).Decision; got != VerifyNoMatch {
				t.Errorf("%q vs %q: Verify=%q, want no_match", tc.expected, tc.offered, got)
			}
		}
	})

	t.Run("live request matches live candidate and live album excuses live tag", func(t *testing.T) {
		liveReq := baseReq
		liveReq.Title = "Hoppipolla (Live at Wembley)"
		if got := DecideRecording(liveReq, []Candidate{{Title: "Hoppipolla (Live)", Artists: []string{"Sigur Ros"}, DurationMS: 275000}}, DefaultPolicy).Decision; got != DecisionSelectable {
			t.Fatalf("live request = %q, want selectable", got)
		}

		liveAlbum := baseReq
		liveAlbum.AlbumName = "Live at Wembley"
		if got := DecideRecording(liveAlbum, []Candidate{{Title: "Hoppipolla (Live)", Artists: []string{"Sigur Ros"}, DurationMS: 275000}}, DefaultPolicy).Decision; got != DecisionSelectable {
			t.Fatalf("live album = %q, want selectable", got)
		}

		if got := DecideRecording(baseReq, []Candidate{{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 275000, Album: "Takk... (Acoustic)"}}, DefaultPolicy).Decision; got != DecisionSkip {
			t.Fatalf("acoustic album = %q, want skip", got)
		}
	})

	t.Run("equal candidates abstain and single candidate needs exact duration", func(t *testing.T) {
		cands := []Candidate{
			{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 275000},
			{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 275000},
		}
		res := DecideRecording(baseReq, cands, DefaultPolicy)
		if res.Decision != DecisionUncertain || res.SelectedIndex != -1 {
			t.Fatalf("equal candidates: %+v", res)
		}

		near := DecideRecording(baseReq, []Candidate{{Title: "Hoppipolla", Artists: []string{"Sigur Ros"}, DurationMS: 275680}}, DefaultPolicy)
		if near.Decision != DecisionUncertain {
			t.Fatalf("single non-exact candidate = %q, want uncertain", near.Decision)
		}
	})
}

func TestEmojiAndSymbolIdentity(t *testing.T) {
	cases := []struct {
		expected string
		offered  string
		want     VerifyDecision
	}{
		{"👋", "👋", VerifyMatched},
		{"❤️", "❤", VerifyMatched},
		{"🌈 (Live)", "🌈 [Live]", VerifyMatched},
		{"❤️", "☀️", VerifyNoMatch},
		{"👋🌈", "👋🌍", VerifyNoMatch},
	}
	for _, tc := range cases {
		req := TrackRequest{Title: tc.expected, Artists: []string{"Coldplay"}, DurationMS: 200000, AlbumName: "Moon"}
		cand := Candidate{Title: tc.offered, FileNameTitle: tc.offered, Artists: []string{"Coldplay"}, DurationMS: 200000, Album: "Moon"}
		if got := VerifyDownloadedRecording(req, cand, DefaultPolicy).Decision; got != tc.want {
			t.Errorf("%q vs %q: Verify = %q, want %q", tc.expected, tc.offered, got, tc.want)
		}
	}

	artistCases := []struct {
		expected string
		offered  string
		want     VerifyDecision
	}{
		{"⛧⛧", "⛧⛧", VerifyMatched},
		{"◯△▢", "◯△▢", VerifyMatched},
		{"(((((☁)))))", "☁", VerifyMatched},
		{"🐳🐰🐮", "🐳🐰🐮", VerifyMatched},
		{"⛧⛧", "◯△▢", VerifyNoMatch},
		{"🐳🐰🐮", "🌳", VerifyNoMatch},
	}
	for _, tc := range artistCases {
		req := TrackRequest{Title: "Song", Artists: []string{tc.expected}, DurationMS: 200000}
		cand := Candidate{Title: "Song", Artists: []string{tc.offered}, DurationMS: 200000}
		if got := VerifyDownloadedRecording(req, cand, DefaultPolicy).Decision; got != tc.want {
			t.Errorf("artist %q vs %q: Verify = %q, want %q", tc.expected, tc.offered, got, tc.want)
		}
	}

	punctReq := TrackRequest{Title: "Song", Artists: []string{"-_-"}, DurationMS: 200000}
	punctFile := Candidate{Title: "Song", Artists: []string{"Some Tag"}, DurationMS: 200000}
	if got := VerifyDownloadedRecording(punctReq, punctFile, DefaultPolicy).Decision; got == VerifyNoMatch {
		t.Fatalf("punctuation-only artist should not conflict")
	}
}

func TestVariousArtistsAndTrackLevelCredits(t *testing.T) {
	vaReq := TrackRequest{
		Title:      "Hooked on a Feeling",
		Artists:    []string{"Various Artists"},
		DurationMS: 173000,
	}
	file := Candidate{
		Title:      "Hooked on a Feeling",
		Artists:    []string{"Blue Swede"},
		DurationMS: 173000,
	}
	if got := VerifyDownloadedRecording(vaReq, file, DefaultPolicy).Decision; got == VerifyNoMatch {
		t.Fatalf("VA request should not conflict with track artist")
	}
	if got := DecideRecording(vaReq, []Candidate{file}, DefaultPolicy).Decision; got != DecisionUncertain {
		t.Fatalf("VA without MBID or track credit = %q, want uncertain", got)
	}

	// Track-level credit from a Various Artists Release manifest resolves the real performer.
	vaRelease := domain.Release{
		MBID:         "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Title:        "Awesome Mix Vol. 1",
		ArtistCredit: "Various Artists",
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:   1,
				Position:     1,
				Title:        "Hooked on a Feeling",
				ArtistCredit: "Blue Swede",
				DurationMS:   173000,
			},
		},
	}
	trackReq := RequestFromManifest(vaRelease, vaRelease.Tracks[0])
	if got := DecideRecording(trackReq, []Candidate{file}, DefaultPolicy).Decision; got != DecisionSelectable {
		t.Fatalf("VA track-level credit = %q, want selectable", got)
	}
}

func TestDuplicateTitleDisambiguation(t *testing.T) {
	// Duplicate titles paired by {disc, position} and by duration when unplaced.
	edges := [][]PairEdge{
		{
			{FileIndex: 0, Score: 0.90},
			{FileIndex: 1, Score: 0.95},
		},
		{
			{FileIndex: 0, Score: 0.95},
			{FileIndex: 1, Score: 0.90},
		},
	}
	res := PairTracksWithFiles(edges, 2)
	if len(res.Pairs) != 2 {
		t.Fatalf("expected 2 pairs, got %d", len(res.Pairs))
	}
	if res.Pairs[0].FileIndex != 1 || res.Pairs[1].FileIndex != 0 {
		t.Fatalf("unexpected pairing: %+v", res.Pairs)
	}

	if got := ComparePosition(2, 3, 2, 203, 15); got != PosSame {
		t.Errorf("disc-hundreds ComparePosition = %q, want same", got)
	}
	if got := ComparePosition(2, 1, 1, 1, 0); got != PosDifferent {
		t.Errorf("wrong-disc ComparePosition = %q, want different", got)
	}
}

func TestKanaToRomajiAndMatchEquivalent(t *testing.T) {
	if !MatchEquivalent("カグヤ", "kaguya") {
		t.Fatalf("expected katakana カグヤ to match kaguya (got %q)", KanaToRomaji("カグヤ"))
	}
	if !MatchEquivalent("さくら", "sakura") {
		t.Fatalf("expected hiragana さくら to match sakura (got %q)", KanaToRomaji("さくら"))
	}
}

func TestCollidingTitleSiblingDisambiguationAndReleaseTrackMBID(t *testing.T) {
	rt1 := "11111111-1111-4111-8111-111111111111"
	rt2 := "22222222-2222-4222-8222-222222222222"
	reqTrack2 := TrackRequest{
		Title:            "[untitled]",
		AlbumName:        "Boku mo Wakaran",
		Artists:          []string{"Bogdan Raczynski"},
		DurationMS:       185000,
		ReleaseTrackMBID: rt2,
		TrackNumber:      2,
		DiscNumber:       1,
		AlbumTrackTitles: []string{"[untitled]", "[untitled]"},
	}

	cands := []Candidate{
		{Title: "[untitled]", Album: "Boku mo Wakaran", Artists: []string{"Bogdan Raczynski"}, DurationMS: 185000, TrackNumber: 1, DiscNumber: 1, ReleaseTrackMBID: rt1},
		{Title: "[untitled]", Album: "Boku mo Wakaran", Artists: []string{"Bogdan Raczynski"}, DurationMS: 185000, TrackNumber: 2, DiscNumber: 1, ReleaseTrackMBID: rt2},
	}
	dec := DecideRecording(reqTrack2, cands, DefaultPolicy)
	if dec.Decision != DecisionSelectable || dec.SelectedIndex != 1 {
		t.Fatalf("DecideRecording colliding titles = (%q, %d), want (selectable, 1); candidates=%+v", dec.Decision, dec.SelectedIndex, dec.Candidates)
	}

	// Without ReleaseTrackMBID, identical titles still break tie by track position.
	candsPosOnly := []Candidate{
		{Title: "[untitled]", Album: "Boku mo Wakaran", Artists: []string{"Bogdan Raczynski"}, DurationMS: 185000, TrackNumber: 1, DiscNumber: 1},
		{Title: "[untitled]", Album: "Boku mo Wakaran", Artists: []string{"Bogdan Raczynski"}, DurationMS: 185000, TrackNumber: 2, DiscNumber: 1},
	}
	decPos := DecideRecording(reqTrack2, candsPosOnly, DefaultPolicy)
	if decPos.Decision != DecisionSelectable || decPos.SelectedIndex != 1 {
		t.Fatalf("DecideRecording colliding titles by pos = (%q, %d), want (selectable, 1)", decPos.Decision, decPos.SelectedIndex)
	}

	// VerifyDownloadedRecording rejects track 1 when expecting colliding-title track 2.
	reqNoRT := reqTrack2
	reqNoRT.ReleaseTrackMBID = ""
	ver := VerifyDownloadedRecording(reqNoRT, candsPosOnly[0], DefaultPolicy)
	if ver.Decision != VerifyNoMatch {
		t.Fatalf("VerifyDownloadedRecording colliding sibling = %q, want no_match (contradictions=%v)", ver.Decision, ver.Match.Contradictions)
	}
}

func TestIsImplausibleFileUsesFileExtNotParentDir(t *testing.T) {
	// 96 kbps opus inside a /FLAC/ folder should NOT be treated as implausible lossless (<128 kbps).
	cand := Candidate{
		Path:       "/music/FLAC/Artist/01.opus",
		Filename:   "01.opus",
		DurationMS: 100_000,
		SizeBytes:  1_200_000, // 96 kbps
	}
	if isImplausibleFile(cand) {
		t.Fatalf("expected 96kbps .opus in /FLAC/ dir to be plausible")
	}
	// Real .flac at 96 kbps IS implausible.
	candFlac := Candidate{
		Path:       "/music/FLAC/Artist/01.flac",
		Filename:   "01.flac",
		DurationMS: 100_000,
		SizeBytes:  1_200_000,
	}
	if !isImplausibleFile(candFlac) {
		t.Fatalf("expected 96kbps .flac to be implausible")
	}
}

func TestIsDiscSubfolderLabel(t *testing.T) {
	for _, yes := range []string{"Disc 1", "CD2", "Disc II", "LP1", "Side A", "Part 1", "ディスク1", "pt ii"} {
		if !IsDiscSubfolderLabel(yes) {
			t.Fatalf("expected IsDiscSubfolderLabel(%q) = true", yes)
		}
	}
	for _, no := range []string{"Greatest Hits", "Album (2024)", "Sideways", "LP"} {
		if IsDiscSubfolderLabel(no) {
			t.Fatalf("expected IsDiscSubfolderLabel(%q) = false", no)
		}
	}
}

func TestMatcherRound2EdgeCases(t *testing.T) {
	// Disambiguation parentheticals must not be treated as bilingual alternate names.
	if sim, ok := ArtistSimilarity([]string{"Muse (UK rock band)"}, []string{"UK rock band"}); ok && sim >= 0.9 {
		t.Fatalf("expected disambiguation tag not treated as bilingual alias, got sim=%v", sim)
	}

	// Trailing bare variant word detection.
	if v := ExtractVariants("Song Title Instrumental"); !v.Instrumental {
		t.Fatalf("expected trailing bare 'Instrumental' to be detected")
	}

	// Word-boundary YouTube noise title matching (avoid false positive on substrings like "sub").
	if IsYouTubeNoiseTitle("Subterranean Homesick Alien", "Subterranean Homesick Alien") {
		t.Fatalf("expected 'Subterranean Homesick Alien' not to match YouTube noise")
	}
	if !IsYouTubeNoiseTitle("Artist - Track (Reaction)", "Track") {
		t.Fatalf("expected '(Reaction)' to match YouTube noise")
	}

	// Cyrillic ё->е folding in nonLatinTitleContradiction.
	if nonLatinTitleContradiction("Ёлка", "Елка") {
		t.Fatalf("expected 'Ёлка' and 'Елка' not to contradict")
	}

	// Date-like prefix in ParseListingTitle must not be treated as track number.
	info := ParseListingTitle("2024-05-01 - Live Session", "Live Session")
	if info.TrackNumber == 2024 {
		t.Fatalf("expected date prefix not to parse as track number 2024")
	}

	// Small rounding tolerance (<=500ms) on single candidate.
	req := TrackRequest{Title: "Song", Artists: []string{"Artist"}, DurationMS: 200000}
	near := DecideRecording(req, []Candidate{{Title: "Song", Artists: []string{"Artist"}, DurationMS: 200300}}, DefaultPolicy)
	if near.Decision != DecisionSelectable {
		t.Fatalf("expected 300ms rounding diff on single candidate to be selectable, got %q", near.Decision)
	}
}

func TestVerifyDownloadedRecordingSameReleaseGroupEditionMismatch(t *testing.T) {
	rgMBID := "11111111-1111-4111-8111-111111111111"
	req := TrackRequest{
		Title:            "Song",
		Artists:          []string{"Artist"},
		DurationMS:       200000,
		ReleaseGroupMBID: rgMBID,
		RecordingMBID:    "aaaa1111-1111-4111-8111-111111111111",
	}
	obs := Candidate{
		Title:            "Song",
		Artists:          []string{"Artist"},
		DurationMS:       200000,
		ReleaseGroupMBID: rgMBID,
		RecordingMBID:    "bbbb2222-2222-4222-8222-222222222222",
	}
	res := VerifyDownloadedRecording(req, obs, DefaultPolicy)
	if res.Decision != VerifyAmbiguous {
		t.Fatalf("expected VerifyAmbiguous for same-release-group edition mismatch, got %q (contras=%v)", res.Decision, res.Match.Contradictions)
	}
}
