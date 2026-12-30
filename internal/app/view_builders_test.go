package app

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestWantedRetryDecision(t *testing.T) {
	cases := []struct {
		name     string
		status   domain.WantedStatus
		peer     string
		wantShow bool
		wantLbl  string
	}{
		{"failed with peer", domain.WantedStatusFailed, "peer1", true, "Blacklist Peer & Retry"},
		{"failed without peer", domain.WantedStatusFailed, "", true, "Retry"},
		{"imported terminal hides retry", domain.WantedStatusImported, "peer1", false, ""},
		{"canceled terminal shows retry", domain.WantedStatusCanceled, "", true, "Retry"},
		{"skipped terminal with peer shows blacklist retry", domain.WantedStatusSkipped, "peer1", true, "Blacklist Peer & Retry"},
		{"downloading with peer", domain.WantedStatusDownloading, "peer2", true, "Blacklist Peer & Retry"},
		{"searching without peer", domain.WantedStatusSearching, "", true, "Retry"},
		{"pending without peer hides retry", domain.WantedStatusPending, "", false, ""},
		{"pending with peer", domain.WantedStatusPending, "peer3", true, "Blacklist Peer & Retry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			show, lbl := WantedRetryDecision(tc.status, tc.peer)
			if show != tc.wantShow || lbl != tc.wantLbl {
				t.Fatalf("WantedRetryDecision(%q, %q) = (%v, %q), want (%v, %q)", tc.status, tc.peer, show, lbl, tc.wantShow, tc.wantLbl)
			}
		})
	}
}

func TestCanonicalURLBuilders(t *testing.T) {
	const rg = "11111111-1111-4111-8111-111111111111"
	const rel = "22222222-2222-4222-8222-222222222222"
	const art = "33333333-3333-4333-8333-333333333333"

	if got := CanonicalAlbumURL(rg, rel, 5); got != "/release-groups/mbz/"+rg+"?release="+rel {
		t.Fatalf("CanonicalAlbumURL(rg, rel, 5) = %q", got)
	}
	if got := CanonicalAlbumURL(rg, "", 5); got != "/release-groups/mbz/"+rg {
		t.Fatalf("CanonicalAlbumURL(rg, empty, 5) = %q", got)
	}
	if got := CanonicalAlbumURL("", rel, 5); got != "/releases/mbz/"+rel {
		t.Fatalf("CanonicalAlbumURL(empty, rel, 5) = %q", got)
	}
	if got := CanonicalAlbumURL("", "", 5); got != "/albums/local/5" {
		t.Fatalf("CanonicalAlbumURL(empty, empty, 5) = %q", got)
	}
	if got := CanonicalArtistURL(art, "Björk"); got != "/artists/mbz/"+art {
		t.Fatalf("CanonicalArtistURL(mbid) = %q", got)
	}
	if got := CanonicalArtistURL("", "Björk"); got != "/artists/local?name=Bj%C3%B6rk" {
		t.Fatalf("CanonicalArtistURL(local) = %q", got)
	}
}
