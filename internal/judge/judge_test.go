package judge

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

const (
	testRecID      = "352f7829-a238-4b00-8cc1-2b0c2613c756"
	testOtherRecID = "e0996a37-c13d-44c3-8060-74939d43fa37"
)

func makeManifest(titles []string, title, artist string, discs [][2]int, secondary ...string) ReleaseManifest {
	tracks := make([]ManifestTrack, len(titles))
	for i, name := range titles {
		disc, pos := 1, i+1
		if len(discs) == len(titles) {
			disc, pos = discs[i][0], discs[i][1]
		}
		tracks[i] = ManifestTrack{
			TrackManifest: domain.TrackManifest{
				DiscNumber:   disc,
				Position:     pos,
				Title:        name,
				ArtistCredit: artist,
				DurationMS:   180000 + i*10000,
			},
		}
	}
	return ReleaseManifest{
		Title:          title,
		ArtistNames:    []string{artist},
		Compilation:    matcher.IsVariousArtists(artist),
		SecondaryTypes: secondary,
		Tracks:         tracks,
	}
}

func fileFor(m ReleaseManifest, idx int, mut ...func(*ListingFile)) ListingFile {
	t := m.Tracks[idx]
	f := ListingFile{
		Title:       t.Title,
		DurationMS:  t.DurationMS,
		TrackNumber: t.Position,
		Path:        fmt.Sprintf("%s/%s/%02d %s.flac", m.ArtistNames[0], m.Title, t.Position, t.Title),
	}
	for _, fn := range mut {
		fn(&f)
	}
	return f
}

func fullListing(m ReleaseManifest, files []ListingFile, artistLabel, albumLabel string) Listing {
	if files == nil {
		files = make([]ListingFile, len(m.Tracks))
		for i := range m.Tracks {
			files[i] = fileFor(m, i)
		}
	}
	return Listing{
		ArtistLabel: artistLabel,
		AlbumLabel:  albumLabel,
		Files:       files,
	}
}

func TestReleaseCompletionAndOrdering(t *testing.T) {
	album := makeManifest([]string{"First Song", "Second Song", "Third Song", "Fourth Song"}, "Album", "The Band", nil)

	t.Run("shuffled file order pairs every track", func(t *testing.T) {
		files := []ListingFile{
			fileFor(album, 3),
			fileFor(album, 1),
			fileFor(album, 0),
			fileFor(album, 2),
		}
		l := fullListing(album, files, "The Band", "Album")
		v := Release(album, l, matcher.DefaultPolicy)
		if v.Kind != VerdictExact {
			t.Fatalf("Kind = %q (%s), want exact", v.Kind, v.Reason)
		}
		want := []int{2, 1, 3, 0}
		if !slices.Equal(v.FileForTrack, want) {
			t.Fatalf("FileForTrack = %v, want %v", v.FileForTrack, want)
		}
		if !ReleaseHolds(album, l, 3, matcher.DefaultPolicy) {
			t.Fatalf("ReleaseHolds(3) = false, want true")
		}
	})

	t.Run("clutter files do not skew counts or extras", func(t *testing.T) {
		files := []ListingFile{
			fileFor(album, 0),
			fileFor(album, 1),
			fileFor(album, 2),
			fileFor(album, 3),
			{Path: "The Band/Album/Album.cue"},
			{Path: "The Band/Album/Album.log"},
			{Path: "The Band/Album/00.m3u"},
			{Path: "The Band/Album/info.nfo"},
		}
		v := Release(album, fullListing(album, files, "The Band", "Album"), matcher.DefaultPolicy)
		if v.Kind != VerdictExact || len(v.Extras) != 0 {
			t.Fatalf("clutter skewed verdict: kind=%q extras=%v", v.Kind, v.Extras)
		}
	})

	t.Run("missing track rejects release but ReleaseHolds stays true for present tracks", func(t *testing.T) {
		files := []ListingFile{fileFor(album, 0), fileFor(album, 1), fileFor(album, 3)}
		l := fullListing(album, files, "The Band", "Album")
		v := Release(album, l, matcher.DefaultPolicy)
		if v.Kind != VerdictRejected || v.Reason != RejectMissingTracks {
			t.Fatalf("verdict = %q/%q, want rejected/missing-tracks", v.Kind, v.Reason)
		}
		if !slices.Equal(v.Missing, []int{2}) {
			t.Fatalf("Missing = %v, want [2]", v.Missing)
		}
		if !ReleaseHolds(album, l, 0, matcher.DefaultPolicy) || ReleaseHolds(album, l, 2, matcher.DefaultPolicy) {
			t.Fatalf("unexpected ReleaseHolds result")
		}
	})
}

func TestBonusHiddenAndDuplicateTitleTolerance(t *testing.T) {
	album := makeManifest([]string{"First Song", "Second Song", "Third Song", "Fourth Song"}, "Album", "The Band", nil)

	t.Run("bonus and hidden tracks tolerated when required tracks covered", func(t *testing.T) {
		cases := []ListingFile{
			{Title: "Bonus Song", DurationMS: 222000, TrackNumber: 5, Path: "The Band/Album/05 Bonus Song.mp3"},
			{Title: "Hidden Track", DurationMS: 95000, Path: "The Band/Album/Hidden Track.flac"},
		}
		for _, bonus := range cases {
			files := []ListingFile{fileFor(album, 0), fileFor(album, 1), fileFor(album, 2), fileFor(album, 3), bonus}
			v := Release(album, fullListing(album, files, "The Band", "Album"), matcher.DefaultPolicy)
			if v.Kind != VerdictExact {
				t.Fatalf("%q: Kind = %q (%s), want exact", bonus.Title, v.Kind, v.Reason)
			}
			if !slices.Equal(v.Extras, []int{4}) {
				t.Fatalf("%q: Extras = %v, want [4]", bonus.Title, v.Extras)
			}
		}
	})

	t.Run("duplicate titles pair by place then by closest duration", func(t *testing.T) {
		interludes := makeManifest([]string{"Interlude", "Interlude"}, "Album", "The Band", nil)
		interludes.Tracks[1].DurationMS = interludes.Tracks[0].DurationMS
		atPlaces := []ListingFile{
			fileFor(interludes, 0, func(f *ListingFile) { f.TrackNumber = 2 }),
			fileFor(interludes, 0, func(f *ListingFile) { f.TrackNumber = 1 }),
		}
		v := Release(interludes, fullListing(interludes, atPlaces, "The Band", "Album"), matcher.DefaultPolicy)
		if !slices.Equal(v.FileForTrack, []int{1, 0}) {
			t.Fatalf("FileForTrack = %v, want [1 0]", v.FileForTrack)
		}

		timed := makeManifest([]string{"Interlude", "Interlude"}, "Album", "The Band", nil)
		timed.Tracks[0].DurationMS = 100000
		timed.Tracks[1].DurationMS = 101000
		unplaced := []ListingFile{
			fileFor(timed, 0, func(f *ListingFile) { f.DurationMS = 100000; f.TrackNumber = 0; f.Path = "" }),
			fileFor(timed, 0, func(f *ListingFile) { f.DurationMS = 102000; f.TrackNumber = 0; f.Path = "" }),
		}
		tv := Release(timed, fullListing(timed, unplaced, "The Band", "Album"), matcher.DefaultPolicy)
		if !slices.Equal(tv.FileForTrack, []int{0, 1}) {
			t.Fatalf("timed FileForTrack = %v, want [0 1]", tv.FileForTrack)
		}
	})

	t.Run("alternate encoding is tracked as a copy not an extra", func(t *testing.T) {
		var files []ListingFile
		for i, tr := range album.Tracks {
			files = append(files,
				fileFor(album, i),
				fileFor(album, i, func(f *ListingFile) {
					f.DurationMS = tr.DurationMS + 400
					f.Path = fmt.Sprintf("The Band/Album/%02d %s.mp3", i+1, tr.Title)
				}),
			)
		}
		v := Release(album, fullListing(album, files, "The Band", "Album"), matcher.DefaultPolicy)
		if v.Kind != VerdictExact || len(v.Extras) != 0 {
			t.Fatalf("Kind=%q Extras=%v, want exact with 0 extras", v.Kind, v.Extras)
		}
		for i, copies := range v.CopiesForTrack {
			if len(copies) != 2 {
				t.Errorf("track %d copies = %v, want 2", i, copies)
			}
		}
	})
}

func TestDiscAwarenessAndPseudoReleases(t *testing.T) {
	t.Run("multi-disc CD folders, running numbers, and disc-hundreds", func(t *testing.T) {
		twoDiscs := makeManifest(
			[]string{"Intro", "Song A", "Intro", "Song B"},
			"Album",
			"The Band",
			[][2]int{{1, 1}, {1, 2}, {2, 1}, {2, 2}},
		)
		twoDiscs.Tracks[2].DurationMS = twoDiscs.Tracks[0].DurationMS

		discFile := func(idx, disc int) ListingFile {
			tr := twoDiscs.Tracks[idx]
			return ListingFile{
				DurationMS: tr.DurationMS,
				Path:       fmt.Sprintf("The Band/Album/CD%d/%02d %s.flac", disc, tr.Position, tr.Title),
			}
		}
		folders := []ListingFile{discFile(2, 2), discFile(3, 2), discFile(0, 1), discFile(1, 1)}
		v := Release(twoDiscs, fullListing(twoDiscs, folders, "The Band", "Album"), matcher.DefaultPolicy)
		if v.Kind != VerdictExact || !slices.Equal(v.FileForTrack, []int{2, 3, 0, 1}) {
			t.Fatalf("multi-disc folder verdict = %q (%v)", v.Kind, v.FileForTrack)
		}

		wrongDisc := []ListingFile{discFile(0, 1), discFile(1, 2), discFile(2, 2), discFile(3, 2)}
		rv := Release(twoDiscs, fullListing(twoDiscs, wrongDisc, "The Band", "Album"), matcher.DefaultPolicy)
		if rv.Kind != VerdictRejected || !slices.Equal(rv.Missing, []int{1}) {
			t.Fatalf("wrongDisc = %q Missing=%v, want rejected/[1]", rv.Kind, rv.Missing)
		}

		hundreds := make([]ListingFile, len(twoDiscs.Tracks))
		for i, tr := range twoDiscs.Tracks {
			hundreds[i] = ListingFile{
				DurationMS: tr.DurationMS,
				Path:       fmt.Sprintf("The Band/Album/%d%02d - %s.flac", tr.DiscNumber, tr.Position, tr.Title),
			}
		}
		hv := Release(twoDiscs, fullListing(twoDiscs, hundreds, "The Band", "Album"), matcher.DefaultPolicy)
		if hv.Kind != VerdictExact {
			t.Fatalf("disc-hundreds = %q (%s), want exact", hv.Kind, hv.Reason)
		}
	})

	t.Run("pseudo-release transl-tracklisting aliases and Various Artists", func(t *testing.T) {
		rel := domain.Release{
			MBID:         "11111111-1111-4111-8111-111111111111",
			Title:        "THE BOOK",
			ArtistCredit: "YOASOBI",
			Tracks: []domain.TrackManifest{
				{DiscNumber: 1, Position: 1, Title: "夜に駆ける", Aliases: []string{"Yoru ni Kakeru"}, DurationMS: 261000},
				{DiscNumber: 1, Position: 2, Title: "群青", Aliases: []string{"Gunjou"}, DurationMS: 248000},
			},
		}
		m := ManifestFromRelease(rel)
		files := []ListingFile{
			{Title: "Yoru ni Kakeru", DurationMS: 261000, TrackNumber: 1, Path: "YOASOBI/THE BOOK/01 Yoru ni Kakeru.flac"},
			{Title: "Gunjou", DurationMS: 248000, TrackNumber: 2, Path: "YOASOBI/THE BOOK/02 Gunjou.flac"},
		}
		v := Release(m, fullListing(m, files, "YOASOBI", "THE BOOK"), matcher.DefaultPolicy)
		if v.Kind != VerdictExact {
			t.Fatalf("pseudo-release aliases = %q (%s)", v.Kind, v.Reason)
		}

		va := makeManifest([]string{"Hooked on a Feeling", "Go All the Way"}, "Awesome Mix Vol. 1", "Various Artists", nil)
		va.Tracks[0].ArtistCredit = "Blue Swede"
		va.Tracks[1].ArtistCredit = "Raspberries"
		vaFiles := []ListingFile{
			fileFor(va, 0, func(f *ListingFile) { f.Artists = []string{"Blue Swede"} }),
			fileFor(va, 1, func(f *ListingFile) { f.Artists = []string{"Raspberries"} }),
		}
		vaVerdict := Release(va, fullListing(va, vaFiles, "Various Artists", "Awesome Mix Vol. 1"), matcher.DefaultPolicy)
		if vaVerdict.Kind != VerdictExact {
			t.Fatalf("Various Artists = %q (%s)", vaVerdict.Kind, vaVerdict.Reason)
		}
	})
}

func TestLabelAndVariantRejections(t *testing.T) {
	album := makeManifest([]string{"First Song", "Second Song", "Third Song", "Fourth Song"}, "Album", "The Band", nil)

	rejectCases := []struct {
		name        string
		artistLabel string
		albumLabel  string
		wantReason  RejectReason
	}{
		{"discography", "The Band", "The Band - Discography", RejectOtherProduct},
		{"tribute", "The Band", "A Tribute to The Band", RejectOtherProduct},
		{"greatest hits", "The Band", "The Band - Greatest Hits", RejectOtherProduct},
		{"artist conflict", "Other Artist", "Album", RejectArtistConflict},
		{"other album", "The Band", "The Band - Other Record (2001)", RejectAlbumConflict},
		{"live label", "The Band", "Album (Live In London)", RejectUnrequestedVariant},
		{"karaoke artist", "The Band Karaoke", "Album", RejectUnrequestedVariant},
		{"covers album", "The Band", "Album (Covers Album)", RejectUnrequestedVariant},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			v := Release(album, fullListing(album, nil, tc.artistLabel, tc.albumLabel), matcher.DefaultPolicy)
			if v.Kind != VerdictRejected || v.Reason != tc.wantReason {
				t.Fatalf("got %q/%q, want rejected/%q", v.Kind, v.Reason, tc.wantReason)
			}
		})
	}

	acceptLabels := []string{
		"The Band - 2001 [FLAC 24bit]",
		"(2001) Album [FLAC]",
		"The.Band-Album-2001-WEB-FLAC",
		"Album (Deluxe Edition)",
	}
	for _, lbl := range acceptLabels {
		v := Release(album, fullListing(album, nil, "The Band", lbl), matcher.DefaultPolicy)
		if v.Kind != VerdictExact {
			t.Errorf("label %q: got %q (%s), want exact", lbl, v.Kind, v.Reason)
		}
	}

	// Mono/Stereo mix suffixes on individual files are tolerated.
	monoFiles := []ListingFile{
		fileFor(album, 0),
		fileFor(album, 1, func(f *ListingFile) { f.Title = "Second Song (Mono)" }),
		fileFor(album, 2, func(f *ListingFile) { f.Title = "Third Song - Mono Version" }),
		fileFor(album, 3, func(f *ListingFile) { f.Title = "Fourth Song (Stereo Mix)" }),
	}
	if v := Release(album, fullListing(album, monoFiles, "The Band", "Album"), matcher.DefaultPolicy); v.Kind != VerdictExact {
		t.Fatalf("mono/stereo files = %q (%v)", v.Kind, v.Markers)
	}

	// Live release group accepts live label and live tracks.
	alive := makeManifest([]string{"Deuce", "Strutter"}, "Alive!", "KISS", nil, "Live")
	aliveFiles := []ListingFile{
		fileFor(alive, 0, func(f *ListingFile) { f.Title = "Deuce (Live)" }),
		fileFor(alive, 1, func(f *ListingFile) { f.Title = "Strutter (Live)" }),
	}
	if v := Release(alive, fullListing(alive, aliveFiles, "KISS", "Alive! (Live 1975)"), matcher.DefaultPolicy); v.Kind != VerdictExact {
		t.Fatalf("live release group = %q (%s)", v.Kind, v.Reason)
	}
}

func TestISRCAndImplausibleFiles(t *testing.T) {
	pressed := makeManifest([]string{"First Song", "Second Song"}, "Album", "The Band", nil)
	pressed.Tracks[0].RecordingMBID = testRecID
	pressed.Tracks[1].RecordingMBID = testOtherRecID

	// ISRC rescues differing title and uses full 10s window.
	files := []ListingFile{
		fileFor(pressed, 0, func(f *ListingFile) {
			f.Title = "Completely Different Title"
			f.DurationMS += 5000
			f.ISRCRecordingMBID = testRecID
		}),
		fileFor(pressed, 1),
	}
	if v := Release(pressed, fullListing(pressed, files, "The Band", "Album"), matcher.DefaultPolicy); v.Kind != VerdictExact {
		t.Fatalf("ISRC rescue = %q (%s)", v.Kind, v.Reason)
	}

	// Multiple implausible files condemn the folder.
	badFiles := []ListingFile{
		fileFor(pressed, 0, func(f *ListingFile) { f.SizeBytes = 1000 }),
		fileFor(pressed, 1, func(f *ListingFile) { f.SizeBytes = 1000 }),
	}
	if v := Release(pressed, fullListing(pressed, badFiles, "The Band", "Album"), matcher.DefaultPolicy); v.Kind != VerdictRejected || v.Reason != RejectImplausibleFile {
		t.Fatalf("implausible files = %q/%q, want rejected/implausible-file", v.Kind, v.Reason)
	}
}

func TestQualityRankingAndCandidateScoring(t *testing.T) {
	t.Run("FLAC > Opus > MP3 ranking and LosslessOnly rejection", func(t *testing.T) {
		prof := DefaultQualityProfile()
		flacHi := ClassifyAdvertisedQuality("01 Song [24bit-96kHz].flac", 0, 0, 0)
		flacStd := ClassifyAdvertisedQuality("01 Song.flac", 0, 0, 0)
		opus := ClassifyAdvertisedQuality("01 Song.opus", 0, 0, 0)
		mp3320 := ClassifyAdvertisedQuality("01 Song.mp3", 320, 0, 0)
		mp3192 := ClassifyAdvertisedQuality("01 Song.mp3", 192, 0, 0)

		if CompareQuality(flacHi, flacStd, prof) >= 0 {
			t.Errorf("expected flac-hires > flac-standard")
		}
		if CompareQuality(flacStd, opus, prof) >= 0 {
			t.Errorf("expected flac-standard > opus")
		}
		if CompareQuality(opus, mp3320, prof) >= 0 {
			t.Errorf("expected opus > mp3-320")
		}
		if CompareQuality(mp3320, mp3192, prof) >= 0 {
			t.Errorf("expected mp3-320 > mp3-192")
		}

		strict := LosslessOnlyProfile()
		if !IsTierEligible(flacStd, strict) {
			t.Errorf("expected flac-standard eligible under LosslessOnly")
		}
		if IsTierEligible(opus, strict) || IsTierEligible(mp3320, strict) {
			t.Errorf("expected opus and mp3-320 rejected under LosslessOnly")
		}
	})

	t.Run("RankCandidates orders FLAC > Opus > MP3 and filters blacklisted peers", func(t *testing.T) {
		album := makeManifest([]string{"First Song", "Second Song"}, "Album", "The Band", nil)
		makeExtFiles := func(ext string, kbps int) []ListingFile {
			return []ListingFile{
				fileFor(album, 0, func(f *ListingFile) {
					f.Path = "The Band/Album/01 First Song." + ext
					f.BitrateKbps = kbps
				}),
				fileFor(album, 1, func(f *ListingFile) {
					f.Path = "The Band/Album/02 Second Song." + ext
					f.BitrateKbps = kbps
				}),
			}
		}

		candidates := []PeerCandidate{
			{Peer: "mp3_peer", Listing: fullListing(album, makeExtFiles("mp3", 320), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 5_000_000},
			{Peer: "bad_peer", Listing: fullListing(album, makeExtFiles("flac", 0), "The Band", "Album"), HasFreeUploadSlot: true},
			{Peer: "opus_peer", Listing: fullListing(album, makeExtFiles("opus", 0), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 3_000_000},
			{Peer: "flac_peer", Listing: fullListing(album, makeExtFiles("flac", 0), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 2_000_000},
		}

		ranked := RankCandidates(album, candidates, DefaultQualityProfile(), []string{"bad_peer"}, matcher.DefaultPolicy)
		if len(ranked) != 4 {
			t.Fatalf("len(ranked) = %d, want 4", len(ranked))
		}
		if ranked[0].Candidate.Peer != "flac_peer" || ranked[1].Candidate.Peer != "opus_peer" || ranked[2].Candidate.Peer != "mp3_peer" {
			t.Fatalf("unexpected order: %s, %s, %s", ranked[0].Candidate.Peer, ranked[1].Candidate.Peer, ranked[2].Candidate.Peer)
		}
		if ranked[3].Accepted || ranked[3].RejectedReason != "blacklisted-peer" {
			t.Fatalf("expected bad_peer rejected as blacklisted-peer, got %+v", ranked[3])
		}

		losslessRanked := RankCandidates(album, candidates, LosslessOnlyProfile(), []string{"bad_peer"}, matcher.DefaultPolicy)
		acceptedCount := 0
		for _, sc := range losslessRanked {
			if sc.Accepted {
				acceptedCount++
			}
		}
		if acceptedCount != 1 || losslessRanked[0].Candidate.Peer != "flac_peer" {
			t.Fatalf("LosslessOnly should accept only flac_peer, got acceptedCount=%d", acceptedCount)
		}
	})

	t.Run("RankCandidates prefers exact cutoff over hires and ranks within tier by speed and queue", func(t *testing.T) {
		album := makeManifest([]string{"First Song", "Second Song"}, "Album", "The Band", nil)
		makeFLACFiles := func(bitDepth, sampleRate int) []ListingFile {
			return []ListingFile{
				fileFor(album, 0, func(f *ListingFile) {
					f.Path = "The Band/Album/01 First Song.flac"
					f.BitDepth = bitDepth
					f.SampleRate = sampleRate
				}),
				fileFor(album, 1, func(f *ListingFile) {
					f.Path = "The Band/Album/02 Second Song.flac"
					f.BitDepth = bitDepth
					f.SampleRate = sampleRate
				}),
			}
		}
		candidates := []PeerCandidate{
			{Peer: "hires_fast", Listing: fullListing(album, makeFLACFiles(24, 96000), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 9_000_000, QueueLength: 0},
			{Peer: "std_slow", Listing: fullListing(album, makeFLACFiles(16, 44100), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 500_000, QueueLength: 2},
			{Peer: "std_fast", Listing: fullListing(album, makeFLACFiles(16, 44100), "The Band", "Album"), HasFreeUploadSlot: true, UploadSpeed: 4_000_000, QueueLength: 1},
		}
		ranked := RankCandidates(album, candidates, DefaultQualityProfile(), nil, matcher.DefaultPolicy)
		if ranked[0].Candidate.Peer != "std_fast" || ranked[1].Candidate.Peer != "std_slow" || ranked[2].Candidate.Peer != "hires_fast" {
			t.Fatalf("unexpected tier/speed order: %s, %s, %s", ranked[0].Candidate.Peer, ranked[1].Candidate.Peer, ranked[2].Candidate.Peer)
		}
	})
}

func TestJudgeReleaseDisambiguatesSymbolAndUntitledTitleCollisions(t *testing.T) {
	rt1 := "11111111-1111-4111-8111-111111111111"
	rt2 := "22222222-2222-4222-8222-222222222222"
	manifest := ManifestFromRelease(domain.Release{
		MBID:         "33333333-3333-4333-8333-333333333333",
		Title:        "YAYAYI",
		ArtistCredit: "YAYAYI",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, ReleaseTrackMBID: rt1, Title: "/", DurationMS: 120000},
			{DiscNumber: 1, Position: 2, ReleaseTrackMBID: rt2, Title: `\`, DurationMS: 120000},
		},
	})
	listing := Listing{
		ArtistLabel: "YAYAYI",
		AlbumLabel:  "YAYAYI",
		Files: []ListingFile{
			{Title: `\`, TrackNumber: 2, DiscNumber: 1, ReleaseTrackMBID: rt2, Path: "YAYAYI/YAYAYI/02.flac", SizeBytes: 20_000_000},
			{Title: "/", TrackNumber: 1, DiscNumber: 1, ReleaseTrackMBID: rt1, Path: "YAYAYI/YAYAYI/01.flac", SizeBytes: 20_000_000},
		},
	}
	v := Release(manifest, listing, matcher.DefaultPolicy)
	if v.Kind != VerdictExact || len(v.FileForTrack) != 2 || v.FileForTrack[0] != 1 || v.FileForTrack[1] != 0 {
		t.Fatalf("unexpected symbol collision verdict: kind=%q reason=%q fileForTrack=%v", v.Kind, v.Reason, v.FileForTrack)
	}
}

func TestEvaluateReleaseWithPressingsFallback(t *testing.T) {
	altFourTrack := ManifestFromRelease(domain.Release{
		MBID:         "rel-four",
		Title:        "Main Album",
		ArtistCredit: "Band",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One", DurationMS: 180000},
			{DiscNumber: 1, Position: 2, Title: "Track Two", DurationMS: 200000},
			{DiscNumber: 1, Position: 3, Title: "Bonus Track", DurationMS: 210000},
			{DiscNumber: 1, Position: 4, Title: "Missing Track", DurationMS: 190000},
		},
	})
	altThreeTrack := ManifestFromRelease(domain.Release{
		MBID:         "rel-three",
		Title:        "Main Album",
		ArtistCredit: "Band",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One", DurationMS: 180000},
			{DiscNumber: 1, Position: 2, Title: "Track Two", DurationMS: 200000},
			{DiscNumber: 1, Position: 3, Title: "Bonus Track", DurationMS: 210000},
		},
	})
	// Primary edition fails on duration mismatch vs listing3; altFourTrack fails on missing track 4; altThreeTrack matches cleanly.
	primaryLong := ManifestFromRelease(domain.Release{
		MBID:         "rel-long",
		Title:        "Main Album",
		ArtistCredit: "Band",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One", DurationMS: 400000},
			{DiscNumber: 1, Position: 2, Title: "Track Two", DurationMS: 200000},
			{DiscNumber: 1, Position: 3, Title: "Bonus Track", DurationMS: 210000},
		},
	})
	listing3 := Listing{
		ArtistLabel: "Band",
		AlbumLabel:  "Main Album",
		Files: []ListingFile{
			{Title: "Track One", TrackNumber: 1, DiscNumber: 1, DurationMS: 180000, Path: "Band/Main Album/01 Track One.flac", SizeBytes: 20_000_000},
			{Title: "Track Two", TrackNumber: 2, DiscNumber: 1, DurationMS: 200000, Path: "Band/Main Album/02 Track Two.flac", SizeBytes: 20_000_000},
			{Title: "Bonus Track", TrackNumber: 3, DiscNumber: 1, DurationMS: 210000, Path: "Band/Main Album/03 Bonus Track.flac", SizeBytes: 20_000_000},
		},
	}

	v, idx := EvaluateReleaseWithPressings(primaryLong, []ReleaseManifest{altFourTrack, altThreeTrack}, listing3, matcher.DefaultPolicy)
	if v.Kind != VerdictExact || idx != 1 {
		t.Fatalf("expected alt pressing idx=1 VerdictExact, got kind=%q reason=%q idx=%d", v.Kind, v.Reason, idx)
	}

	// Artist conflict must never fall back to another pressing.
	wrongArtist := listing3
	wrongArtist.ArtistLabel = "Completely Different Artist"
	v2, idx2 := EvaluateReleaseWithPressings(primaryLong, []ReleaseManifest{altThreeTrack}, wrongArtist, matcher.DefaultPolicy)
	if v2.Kind == VerdictExact || idx2 != -1 {
		t.Fatalf("expected artist conflict to reject without fallback, got kind=%q idx=%d", v2.Kind, idx2)
	}
}

func TestClassifyAdvertisedQualityPrefersFileExtOverParentFolder(t *testing.T) {
	if got := ClassifyAdvertisedQuality("/FLAC/Artist/Album/01 - Track.mp3", 320, 0, 0); got != TierMP3320 {
		t.Fatalf("ClassifyAdvertisedQuality(.mp3 under /FLAC/) = %q, want %q", got, TierMP3320)
	}
	if got := ClassifyAdvertisedQuality("/MP3 320/Artist/Album/01 - Track.flac", 0, 24, 96000); got != TierFLACHiRes {
		t.Fatalf("ClassifyAdvertisedQuality(.flac under /MP3/) = %q, want %q", got, TierFLACHiRes)
	}
	if got := ClassifyAdvertisedQuality("Artist - Album [FLAC]", 0, 0, 0); got != TierFLACStandard {
		t.Fatalf("ClassifyAdvertisedQuality(folder label) = %q, want %q", got, TierFLACStandard)
	}
}

func TestJudgeRound2Fixes(t *testing.T) {
	manifest := makeManifest([]string{"Track"}, "Album", "Artist", nil)
	profile := DefaultQualityProfile()
	profile.Cutoff = TierMP3320

	// tierGroupRank: lossy Cutoff must not outrank FLAC.
	flacCand := PeerCandidate{
		Peer: "flac-peer",
		Listing: Listing{
			ArtistLabel: "Artist",
			AlbumLabel:  "Album",
			Files:       []ListingFile{{Path: "01 - Track.flac", Title: "Track", TrackNumber: 1, DurationMS: 180000, BitDepth: 16, SampleRate: 44100}},
		},
	}
	mp3Cand := PeerCandidate{
		Peer:              "mp3-peer",
		HasFreeUploadSlot: true,
		UploadSpeed:       9_000_000,
		Listing: Listing{
			ArtistLabel: "Artist",
			AlbumLabel:  "Album",
			Files:       []ListingFile{{Path: "01 - Track.mp3", Title: "Track", TrackNumber: 1, DurationMS: 180000, BitrateKbps: 320}},
		},
	}
	ranked := RankCandidates(manifest, []PeerCandidate{mp3Cand, flacCand}, profile, nil, matcher.DefaultPolicy)
	if ranked[0].Candidate.Peer != "flac-peer" {
		t.Fatalf("expected FLAC to outrank lossy cutoff tier, got %q (ranks: %d vs %d)", ranked[0].Candidate.Peer, ranked[0].QualityRank, ranked[1].QualityRank)
	}

	// High-bitrate .ogg must not be classified as TierMP3Other.
	if got := ClassifyAdvertisedQuality("01 - Track.ogg", 320, 0, 0); got != TierM4A320 {
		t.Fatalf("ClassifyAdvertisedQuality(320kbps .ogg) = %q, want %q", got, TierM4A320)
	}

	// albumConflict must not split on '/' when full string matches relTitle.
	if albumConflict("AC/DC", ReleaseManifest{Title: "AC/DC", ArtistNames: []string{"Artist"}}, []string{"Artist"}, matcher.DefaultPolicy) {
		t.Fatalf("expected exact 'AC/DC' album match not to conflict on '/' split")
	}

	// VA artistConflictForManifest evaluates per-track majority.
	vaManifest := ReleaseManifest{
		Title:       "Now Compilation",
		Compilation: true,
	}
	vaListing := Listing{
		ArtistLabel: "Various Artists",
		Files: []ListingFile{
			{Artists: []string{"Artist A"}},
			{Artists: []string{"Artist B"}},
		},
	}
	if artistConflictForManifest(vaManifest, vaListing, []string{"Artist A"}, matcher.DefaultPolicy) {
		t.Fatalf("expected 1/2 VA track match not to conflict")
	}
}
