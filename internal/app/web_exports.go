package app

import (
	"io"
	"net/http"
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

// MusicBrainz catalog/search type aliases and helpers re-exported for web handlers.
type (
	MBCatalogSearchResult = mb.CatalogSearchResult
	MBReleaseGroupHit     = mb.ReleaseGroupHit
	MBRecordingSearchHit  = mb.RecordingSearchHit
)

var (
	BuildMBReleaseSearchQuery = mb.BuildReleaseSearchQuery
	WithMBMaxBusyRetries      = mb.WithMaxBusyRetries
	RankMBReleaseMatches      = mb.RankReleaseMatches
	WithInteractivePriority   = httpclient.WithInteractivePriority
)

// ProxySubsonicTrackStream proxies a Subsonic audio stream for title to w.
func ProxySubsonicTrackStream(w http.ResponseWriter, r *http.Request, dc DownloaderConfig, title string) bool {
	if strings.TrimSpace(dc.SubsonicURL) == "" || strings.TrimSpace(title) == "" {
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
	sResp, err := httpclient.NewClient(30 * time.Second).Do(req)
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
