package slskd

import (
	"errors"
	"net/http"
	"testing"
)

func TestResolveSearchCtxTable(t *testing.T) {
	cases := []struct {
		name            string
		ctx             TrackSearchContext
		wantArtist      string
		wantTrackArtist string
	}{
		{
			name: "standard album track",
			ctx: TrackSearchContext{
				ArtistName: "Burial",
				AlbumName:  "Untrue",
				TrackName:  "Archangel",
			},
			wantArtist:      "Burial",
			wantTrackArtist: "Burial",
		},
		{
			name: "various artists compilation uses first non-VA alias",
			ctx: TrackSearchContext{
				ArtistName:    "Various Artists",
				AlbumName:     "FabricLive 37",
				TrackName:     "Track One",
				ArtistAliases: []string{"Various Artists", "Caspa"},
			},
			wantArtist:      "",
			wantTrackArtist: "Caspa",
		},
		{
			name: "explicit compilation flag with no aliases clears track artist",
			ctx: TrackSearchContext{
				ArtistName:  "Compilation",
				AlbumName:   "Best Of (Deluxe Edition)",
				TrackName:   "Intro",
				Compilation: true,
			},
			wantArtist:      "",
			wantTrackArtist: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveSearchCtx(tc.ctx)
			if got.artistName != tc.wantArtist {
				t.Fatalf("artistName = %q, want %q", got.artistName, tc.wantArtist)
			}
			if got.trackArtist != tc.wantTrackArtist {
				t.Fatalf("trackArtist = %q, want %q", got.trackArtist, tc.wantTrackArtist)
			}
		})
	}
}

func TestClassifySearchAPIError409(t *testing.T) {
	// Explicit logout/disconnect 409 text triggers ErrSoulseekLoggedOut (not ErrSoulseekBanned)
	// and can be cleared on reconnect.
	for _, body := range []string{"Soulseek client is logged out", "LoggedOut", "Server disconnected"} {
		cd, isBan, err := ClassifySearchAPIError(&APIError{StatusCode: http.StatusConflict, Body: body})
		if cd <= 0 || isBan || !errors.Is(err, ErrSoulseekLoggedOut) || errors.Is(err, ErrSoulseekBanned) {
			t.Fatalf("logout/disconnect 409 (%q) = (%v, %v, %v), want ErrSoulseekLoggedOut and !isBan", body, cd, isBan, err)
		}
		cli := &Client{}
		cli.pauseSearches(cd, err)
		if cli.checkSearchPause() == nil {
			t.Fatalf("expected search pause to be active for %q", body)
		}
		cli.clearSearchPauseIfConnected()
		if err := cli.checkSearchPause(); err != nil {
			t.Fatalf("expected search pause to clear on reconnect for %q, got %v", body, err)
		}
	}

	// Unrecognized 409 body does NOT trigger 30m ErrSoulseekLoggedOut cooldown.
	cd2, isBan2, err2 := ClassifySearchAPIError(&APIError{StatusCode: http.StatusConflict, Body: "duplicate search id"})
	if cd2 != 0 || isBan2 || IsBanOrLogoutError(err2) {
		t.Fatalf("unrecognized 409 = (%v, %v, %v), want 0 cooldown and non-ban/logout", cd2, isBan2, err2)
	}
}

func TestSoulseekQueryTextNFCAndSingleRuneCJK(t *testing.T) {
	// NFD combining accent must normalize to NFC before rune filtering.
	if got := SoulseekQueryText("Bjo\u0308rk"); got != "Björk" {
		t.Fatalf("SoulseekQueryText(NFD) = %q, want Björk", got)
	}

	// Single-rune CJK artist name must be preserved in BuildAlbumSearchTiers.
	tiers := BuildAlbumSearchTiers(TrackSearchContext{ArtistName: "嵐", AlbumName: "Time"})
	found := false
	for _, tier := range tiers {
		for _, q := range tier.Queries {
			if q == "嵐 Time" || q == "嵐" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected 1-rune CJK artist query preserved, got %+v", tiers)
	}
}
