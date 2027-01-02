package worker

import (
	"context"
	"net/http"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type isrcTestTagBackend struct {
	tags map[string]tagger.AudioTags
}

func (b *isrcTestTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	return b.tags[path], nil
}

func (b *isrcTestTagBackend) WriteTags(_ context.Context, _ string, _ tagger.TagPatch) error {
	return nil
}

type isrcTestMBClient struct {
	searchTestMBClient
	isrcCalls int
	isrcHits  []mb.RecordingSearchHit
	isrcErr   error
	rgRels    map[string][]domain.Release
}

func (c *isrcTestMBClient) LookupISRC(_ context.Context, _ string) ([]mb.RecordingSearchHit, error) {
	c.isrcCalls++
	if c.isrcErr != nil {
		return nil, c.isrcErr
	}
	return c.isrcHits, nil
}

func (c *isrcTestMBClient) GetReleaseGroupReleases(_ context.Context, rgMBID string) ([]domain.Release, error) {
	return c.rgRels[rgMBID], nil
}

func TestMetadataMatch_ISRCHitFallbackAndMismatch(t *testing.T) {
	const (
		rgID     = "22222222-2222-4222-8222-222222222222"
		relID    = "11111111-1111-4111-8111-111111111111"
		artistID = "33333333-3333-4333-8333-333333333333"
		recID    = "44444444-4444-4444-8444-444444444444"
		path     = "/music/Artist/Album/01.flac"
	)

	grp := localAlbumGroup{
		title:  "Private Eyes",
		artist: "Daryl Hall & John Oates",
		tracks: []store.LibraryTrackRow{
			{ID: 1, Path: path, TrackTitle: "Crazy Eyes", ArtistCredit: "Daryl Hall & John Oates", AlbumTitle: "Private Eyes", DurationMS: 183600, TrackNumber: 1, DiscNumber: 1},
			{ID: 2, Path: "/music/Artist/Album/02.flac", TrackTitle: "Track 2", ArtistCredit: "Daryl Hall & John Oates", AlbumTitle: "Private Eyes", DurationMS: 200000, TrackNumber: 2, DiscNumber: 1},
			{ID: 3, Path: "/music/Artist/Album/03.flac", TrackTitle: "Track 3", ArtistCredit: "Daryl Hall & John Oates", AlbumTitle: "Private Eyes", DurationMS: 210000, TrackNumber: 3, DiscNumber: 1},
		},
	}
	edition := domain.Release{
		MBID:             relID,
		ReleaseGroupMBID: rgID,
		Title:            "Private Eyes",
		ArtistCredit:     "Daryl Hall & John Oates",
		Status:           "Official",
		TrackCount:       3,
		Tracks: []domain.TrackManifest{
			{Position: 1, DiscNumber: 1, Title: "Crazy Eyes", RecordingMBID: recID, DurationMS: 183600},
			{Position: 2, DiscNumber: 1, Title: "Track 2", RecordingMBID: "55555555-5555-4555-8555-555555555555", DurationMS: 200000},
			{Position: 3, DiscNumber: 1, Title: "Track 3", RecordingMBID: "66666666-6666-4666-8666-666666666666", DurationMS: 210000},
		},
	}
	tb := &isrcTestTagBackend{tags: map[string]tagger.AudioTags{
		path: {ISRC: "US-RC1-76-07839"},
	}}
	tg := tagger.New(tagger.NewPathGuard(nil, nil), tb)

	// 1. Valid ISRC hit matches before text search runs.
	mbOK := &isrcTestMBClient{
		searchTestMBClient: searchTestMBClient{
			releases: map[string]domain.Release{relID: edition},
		},
		isrcHits: []mb.RecordingSearchHit{{
			MBID:             recID,
			Title:            "Crazy Eyes",
			ArtistName:       "Daryl Hall & John Oates",
			ArtistMBID:       artistID,
			ReleaseGroupMBID: rgID,
			DurationMS:       183600,
		}},
		rgRels: map[string][]domain.Release{rgID: {edition}},
	}
	wOK := &Worker{mb: mbOK, tagger: tg}
	cand, ok, _, err := wOK.findConfidentAlbumMatch(context.Background(), grp)
	if err != nil || !ok || cand.rel.MBID != relID {
		t.Fatalf("expected ISRC hit match to %s, got ok=%v cand=%+v err=%v", relID, ok, cand, err)
	}
	if mbOK.isrcCalls != 1 || len(mbOK.queries) != 0 {
		t.Fatalf("expected 1 ISRC call and 0 text searches, got isrc=%d text=%d", mbOK.isrcCalls, len(mbOK.queries))
	}

	// 2. ISRC 404 falls back cleanly to text search.
	mb404 := &isrcTestMBClient{
		isrcErr: &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/isrc/USRC17607839"},
		searchTestMBClient: searchTestMBClient{
			searchFn: func(_ string, _ int) ([]domain.Release, error) {
				return []domain.Release{edition}, nil
			},
			releases: map[string]domain.Release{relID: edition},
		},
	}
	w404 := &Worker{mb: mb404, tagger: tg}
	_, ok, _, err = w404.findConfidentAlbumMatch(context.Background(), grp)
	if err != nil || !ok {
		t.Fatalf("expected 404 ISRC fallback to text search, got ok=%v err=%v", ok, err)
	}
	if mb404.isrcCalls != 1 || len(mb404.queries) == 0 {
		t.Fatalf("expected 1 ISRC call followed by text search, got isrc=%d text=%d", mb404.isrcCalls, len(mb404.queries))
	}

	// 3. Duration / title mismatch rejects bad ISRC tag hits.
	if isrcHitConsistent(mb.RecordingSearchHit{Title: "Crazy Eyes", DurationMS: 250000}, grp.tracks[0]) {
		t.Fatal("expected duration mismatch ISRC hit to be rejected")
	}
	if isrcHitConsistent(mb.RecordingSearchHit{Title: "Completely Different Song", DurationMS: 183600}, grp.tracks[0]) {
		t.Fatal("expected title mismatch ISRC hit to be rejected")
	}
}
