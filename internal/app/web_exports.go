package app

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

// ErrInvalidYtdlpBinary re-exports ytdlp.ErrInvalidBinary for web error classification.
var ErrInvalidYtdlpBinary = ytdlp.ErrInvalidBinary

// DefaultCoverArtConfig returns the default cover art provider configuration.
var DefaultCoverArtConfig = coverart.DefaultConfig

// DefaultLyricsConfig returns the default lyrics provider configuration.
var DefaultLyricsConfig = lyrics.DefaultConfig

// Lyrics provider name constants re-exported for web settings handlers.
const (
	LyricProviderLRCLIB    = lyrics.ProviderLRCLIB
	LyricProviderNetEase   = lyrics.ProviderNetEase
	LyricProviderLyricsOVH = lyrics.ProviderLyricsOVH
)

// MBArtistSearchHit re-exports mb.ArtistSearchHit for web handlers.
type MBArtistSearchHit = mb.ArtistSearchHit

// MBCatalogSearchResult re-exports mb.CatalogSearchResult for web handlers.
type MBCatalogSearchResult = mb.CatalogSearchResult

// MBReleaseGroupHit re-exports mb.ReleaseGroupHit for web handlers.
type MBReleaseGroupHit = mb.ReleaseGroupHit

// MBRecordingSearchHit re-exports mb.RecordingSearchHit for web handlers.
type MBRecordingSearchHit = mb.RecordingSearchHit

// BuildMBReleaseSearchQuery builds a fielded MusicBrainz release search query.
var BuildMBReleaseSearchQuery = mb.BuildReleaseSearchQuery

// WithMBMaxBusyRetries configures retry budget on MusicBrainz requests.
var WithMBMaxBusyRetries = mb.WithMaxBusyRetries

// RankMBReleaseMatches ranks MusicBrainz release candidates for web matching.
var RankMBReleaseMatches = mb.RankReleaseMatches

// ProxySubsonicTrackStream proxies a Subsonic audio stream for title to w.
// Uses httpclient.NewClient rather than NewSafeClient because admin-configured
// Subsonic/Navidrome instances commonly run on loopback, Docker, or LAN hosts;
// redirects are restricted to the configured Subsonic host.
func ProxySubsonicTrackStream(w http.ResponseWriter, r *http.Request, dc DownloaderConfig, title string) bool {
	if strings.TrimSpace(dc.SubsonicURL) == "" || strings.TrimSpace(title) == "" {
		return false
	}
	baseParsed, err := url.Parse(strings.TrimSpace(dc.SubsonicURL))
	if err != nil || baseParsed.Host == "" {
		return false
	}
	sc := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	songs, err := sc.Search3(r.Context(), title, 1)
	if err != nil || len(songs) == 0 {
		return false
	}
	streamURL, err := sc.BuildStreamURL(songs[0].ID)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, streamURL, nil)
	if err != nil {
		return false
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	client := httpclient.NewClient(30 * time.Second)
	client.CheckRedirect = func(nextReq *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		if !strings.EqualFold(nextReq.URL.Host, baseParsed.Host) {
			return fmt.Errorf("blocked cross-host subsonic redirect to %q", nextReq.URL.Host)
		}
		return nil
	}
	sResp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer sResp.Body.Close()
	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := sResp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if sResp.StatusCode >= 200 && sResp.StatusCode < 400 {
		w.WriteHeader(sResp.StatusCode)
	}
	_, _ = io.Copy(w, sResp.Body)
	return true
}
