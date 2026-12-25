package slskd

import (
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
	// Explicit logout text triggers 30m ban/logout cooldown.
	cd, _, err := ClassifySearchAPIError(&APIError{StatusCode: http.StatusConflict, Body: "Soulseek client is logged out"})
	if cd <= 0 || !IsBanOrLogoutError(err) {
		t.Fatalf("explicit logout 409 = (%v, %v), want cooldown + IsBanOrLogoutError", cd, err)
	}

	// Unrecognized 409 body does NOT trigger 30m ErrSoulseekLoggedOut cooldown.
	cd2, isBan2, err2 := ClassifySearchAPIError(&APIError{StatusCode: http.StatusConflict, Body: "duplicate search id"})
	if cd2 != 0 || isBan2 || IsBanOrLogoutError(err2) {
		t.Fatalf("unrecognized 409 = (%v, %v, %v), want 0 cooldown and non-ban/logout", cd2, isBan2, err2)
	}
}
