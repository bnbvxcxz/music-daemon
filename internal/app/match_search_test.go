package app

import (
	"context"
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
