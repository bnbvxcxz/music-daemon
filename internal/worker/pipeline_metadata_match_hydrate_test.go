package worker

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type stubHydratingMBClient struct {
	fakeMBClient
	editions     []domain.Release
	releases     map[string]domain.Release
	getRelCalls  []string
}

func (s *stubHydratingMBClient) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	return s.editions, nil
}

func (s *stubHydratingMBClient) GetRelease(_ context.Context, id string) (domain.Release, error) {
	s.getRelCalls = append(s.getRelCalls, id)
	return s.releases[id], nil
}

func TestMetadataMatchHydratesTracklessRGEditions(t *testing.T) {
	const (
		rgMBID      = "11111111-1111-4111-8111-111111111111"
		relWrongCnt = "22222222-2222-4222-8222-222222222222"
		relMatch    = "33333333-3333-4333-8333-333333333333"
	)

	// Realistic GetReleaseGroupReleases output under inc=media+artist-credits+labels: Tracks is nil/empty, only TrackCount is set.
	cli := &stubHydratingMBClient{
		editions: []domain.Release{
			{MBID: relWrongCnt, ReleaseGroupMBID: rgMBID, Title: "OK Computer", ArtistCredit: "Radiohead", TrackCount: 13},
			{MBID: relMatch, ReleaseGroupMBID: rgMBID, Title: "OK Computer", ArtistCredit: "Radiohead", TrackCount: 3},
		},
		releases: map[string]domain.Release{
			relMatch: {
				MBID:             relMatch,
				ReleaseGroupMBID: rgMBID,
				Title:            "OK Computer",
				ArtistCredit:     "Radiohead",
				TrackCount:       3,
				Tracks: []domain.TrackManifest{
					{Title: "Airbag", DurationMS: 284000},
					{Title: "Paranoid Android", DurationMS: 383000},
					{Title: "Subterranean Homesick Alien", DurationMS: 267000},
				},
			},
		},
	}

	grp := localAlbumGroup{
		rgMBID: rgMBID,
		artist: "Radiohead",
		title:  "OK Computer",
		tracks: []store.LibraryTrackRow{
			{TrackNumber: 1, ArtistCredit: "Radiohead", AlbumTitle: "OK Computer", TrackTitle: "Airbag", DurationMS: 284000},
			{TrackNumber: 2, ArtistCredit: "Radiohead", AlbumTitle: "OK Computer", TrackTitle: "Paranoid Android", DurationMS: 383000},
			{TrackNumber: 3, ArtistCredit: "Radiohead", AlbumTitle: "OK Computer", TrackTitle: "Subterranean Homesick Alien", DurationMS: 267000},
		},
	}

	w := NewWorker(Config{}, &store.Store{}, nil, cli, nil, nil, nil, nil, nil, nil, nil)

	cand, ok, reason, err := w.findMatchViaExistingRG(context.Background(), grp)
	if err != nil || !ok || cand.rel.MBID != relMatch {
		t.Fatalf("findMatchViaExistingRG = (ok=%v, mbid=%s, reason=%q, err=%v), want %s", ok, cand.rel.MBID, reason, err, relMatch)
	}
	if len(cli.getRelCalls) != 1 || cli.getRelCalls[0] != relMatch {
		t.Fatalf("expected only track-count-matching release %s to be hydrated, got calls=%v", relMatch, cli.getRelCalls)
	}

	cli.getRelCalls = nil
	hit := mb.RecordingSearchHit{
		MBID:             "44444444-4444-4444-8444-444444444444",
		Title:            "Airbag",
		DurationMS:       284000,
		ReleaseGroupMBID: rgMBID,
	}
	cand2, ok2, err2 := w.matchSingleISRCHit(context.Background(), grp, grp.tracks[0], hit, cli)
	if err2 != nil || !ok2 || cand2.rel.MBID != relMatch {
		t.Fatalf("matchSingleISRCHit = (ok=%v, mbid=%s, err=%v), want %s", ok2, cand2.rel.MBID, err2, relMatch)
	}
	if len(cli.getRelCalls) != 1 || cli.getRelCalls[0] != relMatch {
		t.Fatalf("expected matchSingleISRCHit to hydrate only %s, got calls=%v", relMatch, cli.getRelCalls)
	}
}
