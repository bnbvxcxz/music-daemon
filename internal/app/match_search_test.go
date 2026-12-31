package app

import (
	"context"
	"net/http"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

type spyMatchCatalogFetcher struct {
	relLimit int
	recLimit int
	releases []domain.Release
	recs     []mb.RecordingSearchHit
}

func (s *spyMatchCatalogFetcher) SearchCatalog(context.Context, string) (mb.CatalogSearchResult, error) {
	return mb.CatalogSearchResult{}, nil
}

func (s *spyMatchCatalogFetcher) GetArtistProfile(context.Context, string) (mb.ArtistProfile, error) {
	return mb.ArtistProfile{}, nil
}

func (s *spyMatchCatalogFetcher) GetRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (s *spyMatchCatalogFetcher) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	return nil, nil
}

func (s *spyMatchCatalogFetcher) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (s *spyMatchCatalogFetcher) SearchReleases(_ context.Context, _ string, limit int) ([]domain.Release, error) {
	s.relLimit = limit
	return s.releases, nil
}

func (s *spyMatchCatalogFetcher) SearchRecordings(_ context.Context, _ string, limit int) ([]mb.RecordingSearchHit, error) {
	s.recLimit = limit
	return s.recs, nil
}

func TestSearchMatchCandidatesLimit25AndReranking(t *testing.T) {
	spy := &spyMatchCatalogFetcher{
		releases: []domain.Release{
			{MBID: "11111111-1111-4111-8111-111111111111", Title: "Blue Skies Live Compilation", ArtistCredit: "Various Artists", Status: "Official"},
			{MBID: "22222222-2222-4222-8222-222222222222", Title: "Blue Skies", ArtistCredit: "Target Artist", Status: "Bootleg"},
			{MBID: "33333333-3333-4333-8333-333333333333", Title: "Blue Skies (Deluxe Edition)", ArtistCredit: "Target Artist", Status: "Official"},
		},
		recs: []mb.RecordingSearchHit{
			{MBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Title: "Night Drive (Remix)", ArtistName: "Someone Else"},
			{MBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Title: "Night Drive", ArtistName: "Target Artist"},
		},
	}

	b := &StoreBackend{}
	b.SetCatalogFetcher(spy)

	rels, _, err := b.SearchMatchCandidates(context.Background(), "release", `artist:"Target Artist" AND release:"Blue Skies"`)
	if err != nil {
		t.Fatalf("SearchMatchCandidates release err: %v", err)
	}
	if spy.relLimit != 25 {
		t.Fatalf("expected release search limit 25, got %d", spy.relLimit)
	}
	if len(rels) != 3 {
		t.Fatalf("expected 3 releases, got %d", len(rels))
	}
	if rels[0].MBID != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("expected official exact match first, got %s (%q / %s)", rels[0].MBID, rels[0].Title, rels[0].Status)
	}
	if rels[1].MBID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("expected bootleg exact match second ahead of partial compilation, got %s", rels[1].MBID)
	}

	_, recs, err := b.SearchMatchCandidates(context.Background(), "recording", `artist:"Target Artist" AND recording:"Night Drive"`)
	if err != nil {
		t.Fatalf("SearchMatchCandidates recording err: %v", err)
	}
	if spy.recLimit != 25 {
		t.Fatalf("expected recording search limit 25, got %d", spy.recLimit)
	}
	if len(recs) != 2 || recs[0].MBID != "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb" {
		t.Fatalf("expected exact recording match first, got %+v", recs)
	}
}

func TestRelaxMBFieldedQuery(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   `artist:"Björk" AND release:"Homogenic (Deluxe Edition) [FLAC]"`,
			want: "bjork homogenic",
		},
		{
			in:   `artist:"Sigur Rós" AND recording:"Hoppípolla (Remastered)"`,
			want: "sigur ros hoppipolla",
		},
		{
			in:   `Café Tacvba - Re [FLAC]`,
			want: "cafe tacvba re",
		},
	}
	for _, tc := range cases {
		if got := relaxMBFieldedQuery(tc.in); got != tc.want {
			t.Fatalf("relaxMBFieldedQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type stubMBIDProbeFetcher struct {
	spyMatchCatalogFetcher
	rgErr   error
	relErr  error
	rgCalls int
	rlCalls int
}

func (s *stubMBIDProbeFetcher) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	s.rgCalls++
	return nil, s.rgErr
}

func (s *stubMBIDProbeFetcher) GetRelease(context.Context, string) (domain.Release, error) {
	s.rlCalls++
	return domain.Release{}, s.relErr
}

func TestResolveSearchMBIDRemoteStopsOnUpstreamError(t *testing.T) {
	mbid := "11111111-1111-4111-8111-111111111111"
	fetcher := &stubMBIDProbeFetcher{
		rgErr: &mb.APIError{StatusCode: http.StatusServiceUnavailable, Endpoint: "/release-group"},
	}
	b := &StoreBackend{}
	b.SetCatalogFetcher(fetcher)

	_, ok, err := b.resolveSearchMBIDRemote(context.Background(), mbid)
	if ok || err == nil {
		t.Fatalf("expected upstream error, got ok=%v err=%v", ok, err)
	}
	if fetcher.rgCalls != 1 || fetcher.rlCalls != 0 {
		t.Fatalf("expected probe to stop after 503 on release-group, got rg=%d rl=%d", fetcher.rgCalls, fetcher.rlCalls)
	}

	// 404 should continue probing the next MBID kind.
	fetcher.rgCalls = 0
	fetcher.rlCalls = 0
	fetcher.rgErr = &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/release-group"}
	fetcher.relErr = &mb.APIError{StatusCode: http.StatusNotFound, Endpoint: "/release"}
	_, ok, err = b.resolveSearchMBIDRemote(context.Background(), mbid)
	if ok || err != nil {
		t.Fatalf("expected clean not-found (nil err) on 404s, got ok=%v err=%v", ok, err)
	}
	if fetcher.rgCalls != 1 || fetcher.rlCalls != 1 {
		t.Fatalf("expected probe to continue after 404, got rg=%d rl=%d", fetcher.rgCalls, fetcher.rlCalls)
	}
}

func TestExtractMBIDFromHint(t *testing.T) {
	const id = "f6340436-6e21-4c91-9504-7d6639dd9349"
	cases := map[string]string{
		"Drift Episode 2 (" + id + ")": id,
		id:                             id,
		"Review release MBID":          "",
		"":                             "",
	}
	for in, want := range cases {
		if got := extractMBIDFromHint(in); got != want {
			t.Fatalf("extractMBIDFromHint(%q) = %q, want %q", in, got, want)
		}
	}
}
