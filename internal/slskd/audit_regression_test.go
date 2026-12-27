package slskd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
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

func TestWaitForTransfersOutageVanishedAndQueueProgress(t *testing.T) {
	// 1. Sustained ListDownloads failures return ErrTransientOutage.
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srvErr.Close()
	cliErr := NewClient(srvErr.URL, WithPollInterval(10*time.Millisecond), WithStallTimeout(40*time.Millisecond))
	if _, err := cliErr.WaitForTransfers(context.Background(), "peer1", []string{"tr-1"}); !errors.Is(err, ErrTransientOutage) {
		t.Fatalf("sustained ListDownloads error = %v, want ErrTransientOutage", err)
	}

	// 2. Vanished transfer fails fast with ErrTransferFailed.
	srvVanish := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer srvVanish.Close()
	cliVanish := NewClient(srvVanish.URL, WithPollInterval(10*time.Millisecond), WithStallTimeout(50*time.Millisecond))
	if _, err := cliVanish.WaitForTransfers(context.Background(), "peer1", []string{"tr-missing"}); !errors.Is(err, ErrTransferFailed) {
		t.Fatalf("vanished transfer error = %v, want ErrTransferFailed", err)
	}

	// 3. Queue-progress (decreasing PlaceInQueue) resets stall timer until completion.
	var calls atomic.Int32
	srvQueue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		state := "Queued, Remotely"
		place := max(1, 5-int(n))
		var bytes int64
		if n >= 5 {
			state = "Completed, Succeeded"
			bytes = 100
			place = 0
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"username": "peer1",
			"directories": []map[string]any{{
				"directory": "Album",
				"files": []map[string]any{{
					"id":               "tr-q",
					"filename":         "01.flac",
					"state":            state,
					"bytesTransferred": bytes,
					"size":             100,
					"placeInQueue":     place,
				}},
			}},
		}})
	}))
	defer srvQueue.Close()
	cliQueue := NewClient(srvQueue.URL, WithPollInterval(15*time.Millisecond), WithStallTimeout(80*time.Millisecond))
	trs, err := cliQueue.WaitForTransfers(context.Background(), "peer1", []string{"tr-q"})
	if err != nil || len(trs) != 1 {
		t.Fatalf("queue progress transfer failed: trs=%+v err=%v", trs, err)
	}
}
