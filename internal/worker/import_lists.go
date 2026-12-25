// Package worker provides scheduled import list synchronization for ListenBrainz,
// Last.fm, and M3U playlists, queuing missing tracks for acquisition.
package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

// ImportList represents ImportList data.
type ImportList struct {
	ID           int64
	Name         string
	Kind         string // listenbrainz | lastfm | m3u
	Source       string
	BaseURL      string
	Enabled      bool
	LastSyncedAt string
	LastError    string
}

// ImportEntry represents ImportEntry data.
type ImportEntry struct {
	Artist        string
	Title         string
	RecordingMBID string
}

// SyncAllImportLists implements SyncAllImportLists.
func (w *Worker) SyncAllImportLists(ctx context.Context) error {
	if !w.st.HasDB() || w.queue == nil {
		return nil
	}
	rows, err := w.st.Wanted().ListImportLists(ctx, true)
	if err != nil {
		return err
	}
	var dc struct {
		ListenBrainzURL string `json:"listenbrainz_url"`
	}
	_, _ = w.st.State().GetJSON(ctx, store.StateKeyDownloaderConfig, &dc)
	hc := httpclient.NewSafeClient(20 * time.Second)
	for _, r := range rows {
		l := ImportList{ID: r.ID, Name: r.Name, Kind: r.Kind, Source: r.Source, BaseURL: dc.ListenBrainzURL, Enabled: r.Enabled}
		var listHC *http.Client
		if strings.TrimSpace(l.BaseURL) != "" && strings.EqualFold(strings.TrimSpace(l.Kind), "listenbrainz") {
			listHC = httpclient.NewClient(20 * time.Second)
		} else {
			listHC = hc
		}
		_, _ = SyncImportList(ctx, w.st, w.queue, l, listHC)
	}
	return nil
}

// SyncImportList performs SyncImportList.
func SyncImportList(ctx context.Context, st *store.Store, queue JobQueue, list ImportList, hc *http.Client) (int, error) {
	entries, err := FetchImportListEntries(ctx, list, hc)
	if err != nil {
		if st.HasDB() && list.ID > 0 {
			_ = st.Wanted().UpdateImportListSync(ctx, list.ID, err.Error(), false)
		}
		return 0, err
	}

	queued := 0
	for _, e := range entries {
		artist := strings.TrimSpace(e.Artist)
		title := strings.TrimSpace(e.Title)
		if title == "" {
			continue
		}
		recMBID := domain.NormalizeMBID(e.RecordingMBID)
		if !domain.IsValidMBID(recMBID) {
			recMBID = ""
		}
		if st.HasDB() && importEntryOwnedOrQueued(ctx, st, recMBID, artist, title) {
			continue
		}
		if !st.HasDB() || queue == nil {
			continue
		}
		wantedID, insertErr := st.Wanted().InsertWanted(ctx, store.WantedInsert{
			Kind:          "recording",
			RecordingMBID: recMBID,
			ArtistName:    artist,
			Title:         title,
			Status:        string(domain.WantedStatusPending),
		})
		if insertErr != nil {
			continue
		}
		if _, err := queue.Enqueue(ctx, JobKindRecordingAcquire, RecordingAcquirePayload{
			WantedID:      wantedID,
			RecordingMBID: recMBID,
			ArtistName:    artist,
			Title:         title,
		}, time.Now().UTC()); err != nil {
			_ = st.Wanted().UpdateWantedStatus(ctx, wantedID, string(domain.WantedStatusFailed), err.Error())
		} else {
			queued++
		}
	}

	if st.HasDB() && list.ID > 0 {
		_ = st.Wanted().UpdateImportListSync(ctx, list.ID, "", true)
	}
	return queued, nil
}

func importEntryOwnedOrQueued(ctx context.Context, st *store.Store, recMBID, artist, title string) bool {
	if owned, err := st.Tracks().HasTrackByRecordingOrName(ctx, recMBID, artist, title); err == nil && owned {
		return true
	}
	if queued, err := st.Wanted().HasAnyWantedForRecording(ctx, recMBID, artist, title); err == nil && queued {
		return true
	}
	return false
}

// ResolveListenBrainzURL builds a ListenBrainz listens endpoint URL from baseURL and username/URL source.
func ResolveListenBrainzURL(baseURL, source string) string {
	src := strings.TrimSpace(source)
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return src
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.listenbrainz.org"
	}
	return base + "/1/user/" + url.PathEscape(src) + "/listens?count=25"
}

// FetchImportListEntries performs FetchImportListEntries.
func FetchImportListEntries(ctx context.Context, list ImportList, hc *http.Client) ([]ImportEntry, error) {
	if hc == nil {
		if strings.TrimSpace(list.BaseURL) != "" && strings.EqualFold(strings.TrimSpace(list.Kind), "listenbrainz") {
			hc = httpclient.NewClient(20 * time.Second)
		} else {
			hc = httpclient.NewSafeClient(20 * time.Second)
		}
	}
	src := strings.TrimSpace(list.Source)
	if src == "" {
		return nil, fmt.Errorf("import list source is empty")
	}
	switch strings.ToLower(strings.TrimSpace(list.Kind)) {
	case "listenbrainz":
		targetURL := ResolveListenBrainzURL(list.BaseURL, src)
		body, err := fetchURLBytes(ctx, hc, targetURL)
		if err != nil {
			return nil, err
		}
		return parseListenBrainzJSON(body)
	case "lastfm":
		if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
			return nil, fmt.Errorf("lastfm source must be an http(s) RSS or API JSON URL")
		}
		body, err := fetchURLBytes(ctx, hc, src)
		if err != nil {
			return nil, err
		}
		return parseLastFMResponse(body)
	case "m3u":
		if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
			return nil, fmt.Errorf("m3u source must be an http(s) URL")
		}
		body, err := fetchURLBytes(ctx, hc, src)
		if err != nil {
			return nil, err
		}
		return parseM3UEntries(string(body)), nil
	case "deezer":
		apiURL := resolveDeezerPlaylistURL(src)
		if apiURL == "" {
			return nil, fmt.Errorf("invalid deezer playlist source %q", src)
		}
		body, err := fetchURLBytes(ctx, hc, apiURL)
		if err != nil {
			return nil, err
		}
		return parseDeezerPlaylistJSON(body)
	case "spotify":
		embedURL := resolveSpotifyPlaylistEmbedURL(src)
		if embedURL == "" {
			return nil, fmt.Errorf("invalid spotify playlist source %q", src)
		}
		body, err := fetchURLBytes(ctx, hc, embedURL)
		if err != nil {
			return nil, err
		}
		return parseSpotifyEmbedHTML(body)
	case "ytmusic", "youtube_music":
		plURL := resolveYTMusicPlaylistURL(src)
		if plURL == "" {
			return nil, fmt.Errorf("invalid youtube music playlist source %q", src)
		}
		body, err := fetchURLBytes(ctx, hc, plURL)
		if err != nil {
			return nil, err
		}
		return parseYTMusicPlaylistHTML(body)
	default:
		return nil, fmt.Errorf("unsupported import list kind %q", list.Kind)
	}
}

func fetchURLBytes(ctx context.Context, hc *http.Client, targetURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid import list URL %q", targetURL)
	}
	return httpclient.DoBytes(ctx, hc, httpclient.JSONRequest{
		URL:      targetURL,
		Headers:  map[string]string{"User-Agent": "music-daemon/1.0"},
		MaxBytes: 4 << 20,
	})
}

func parseListenBrainzJSON(data []byte) ([]ImportEntry, error) {
	var env struct {
		Payload struct {
			Listens []struct {
				TrackMetadata struct {
					ArtistName     string `json:"artist_name"`
					TrackName      string `json:"track_name"`
					AdditionalInfo struct {
						RecordingMBID string `json:"recording_mbid"`
					} `json:"additional_info"`
				} `json:"track_metadata"`
			} `json:"listens"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("parse listenbrainz json: %w", err)
	}
	var out []ImportEntry
	for _, l := range env.Payload.Listens {
		title := strings.TrimSpace(l.TrackMetadata.TrackName)
		if title == "" {
			continue
		}
		out = append(out, ImportEntry{
			Artist:        strings.TrimSpace(l.TrackMetadata.ArtistName),
			Title:         title,
			RecordingMBID: strings.TrimSpace(l.TrackMetadata.AdditionalInfo.RecordingMBID),
		})
	}
	return out, nil
}

func parseLastFMResponse(data []byte) ([]ImportEntry, error) {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") {
		var env struct {
			RecentTracks struct {
				Track []struct {
					Name   string `json:"name"`
					MBID   string `json:"mbid"`
					Artist struct {
						Text string `json:"#text"`
						Name string `json:"name"`
					} `json:"artist"`
				} `json:"track"`
			} `json:"recenttracks"`
			TopTracks struct {
				Track []struct {
					Name   string `json:"name"`
					MBID   string `json:"mbid"`
					Artist struct {
						Name string `json:"name"`
					} `json:"artist"`
				} `json:"track"`
			} `json:"toptracks"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			return nil, fmt.Errorf("parse lastfm json: %w", err)
		}
		var out []ImportEntry
		for _, t := range env.RecentTracks.Track {
			artist := strings.TrimSpace(t.Artist.Text)
			if artist == "" {
				artist = strings.TrimSpace(t.Artist.Name)
			}
			if t.Name != "" {
				out = append(out, ImportEntry{Artist: artist, Title: strings.TrimSpace(t.Name), RecordingMBID: strings.TrimSpace(t.MBID)})
			}
		}
		for _, t := range env.TopTracks.Track {
			if t.Name != "" {
				out = append(out, ImportEntry{Artist: strings.TrimSpace(t.Artist.Name), Title: strings.TrimSpace(t.Name), RecordingMBID: strings.TrimSpace(t.MBID)})
			}
		}
		return out, nil
	}

	var rss struct {
		Channel struct {
			Items []struct {
				Title string `xml:"title"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(data, &rss); err != nil {
		return nil, fmt.Errorf("parse lastfm rss: %w", err)
	}
	var out []ImportEntry
	for _, it := range rss.Channel.Items {
		if a, t := splitArtistTitle(it.Title); t != "" {
			out = append(out, ImportEntry{Artist: a, Title: t})
		}
	}
	return out, nil
}

func parseM3UEntries(content string) []ImportEntry {
	var out []ImportEntry
	var pendingArtist, pendingTitle string
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#EXTINF:") {
			if idx := strings.Index(line, ","); idx >= 0 {
				pendingArtist, pendingTitle = splitArtistTitle(line[idx+1:])
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		artist, title := pendingArtist, pendingTitle
		pendingArtist, pendingTitle = "", ""
		if title == "" {
			base := strings.TrimSuffix(filepath.Base(line), filepath.Ext(line))
			artist, title = splitArtistTitle(base)
		}
		if title != "" {
			out = append(out, ImportEntry{Artist: artist, Title: title})
		}
	}
	return out
}

func splitArtistTitle(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	for _, sep := range []string{" - ", " – ", " — "} {
		if parts := strings.SplitN(raw, sep, 2); len(parts) == 2 {
			return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		}
	}
	return "", raw
}

var (
	deezerIDRe    = regexp.MustCompile(`(\d{4,})`)
	spotifyIDRe   = regexp.MustCompile(`(?:playlist[/:])([A-Za-z0-9]{10,})`)
	nextDataRe    = regexp.MustCompile(`(?s)<script[^>]*id="__NEXT_DATA__"[^>]*>(.*?)</script>`)
	ytInitialRe   = regexp.MustCompile(`(?s)var ytInitialData\s*=\s*(\{.*?\});`)
	ytMusicItemRe = regexp.MustCompile(`"title":\s*\{"runs":\s*\[\{"text":\s*"([^"]+)"`)
)

func resolveDeezerPlaylistURL(src string) string {
	s := strings.TrimSpace(src)
	if strings.HasPrefix(s, "https://api.deezer.com/") {
		return s
	}
	if m := deezerIDRe.FindStringSubmatch(s); len(m) == 2 {
		return "https://api.deezer.com/playlist/" + m[1] + "/tracks?limit=100"
	}
	return ""
}

func parseDeezerPlaylistJSON(data []byte) ([]ImportEntry, error) {
	var env struct {
		Data []struct {
			Title  string `json:"title"`
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("parse deezer playlist json: %w", err)
	}
	var out []ImportEntry
	for _, tr := range env.Data {
		title := strings.TrimSpace(tr.Title)
		if title == "" {
			continue
		}
		out = append(out, ImportEntry{
			Artist: strings.TrimSpace(tr.Artist.Name),
			Title:  title,
		})
	}
	return out, nil
}

func resolveSpotifyPlaylistEmbedURL(src string) string {
	s := strings.TrimSpace(src)
	if strings.HasPrefix(s, "https://open.spotify.com/embed/") {
		return s
	}
	if m := spotifyIDRe.FindStringSubmatch(s); len(m) == 2 {
		return "https://open.spotify.com/embed/playlist/" + m[1]
	}
	return ""
}

func parseSpotifyEmbedHTML(data []byte) ([]ImportEntry, error) {
	m := nextDataRe.FindSubmatch(data)
	if len(m) < 2 {
		return nil, fmt.Errorf("spotify embed page missing __NEXT_DATA__")
	}
	var env struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							TrackList []struct {
								Title    string `json:"title"`
								Subtitle string `json:"subtitle"`
							} `json:"trackList"`
						} `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(m[1], &env); err != nil {
		return nil, fmt.Errorf("parse spotify embed json: %w", err)
	}
	var out []ImportEntry
	for _, tr := range env.Props.PageProps.State.Data.Entity.TrackList {
		title := strings.TrimSpace(tr.Title)
		if title == "" {
			continue
		}
		out = append(out, ImportEntry{
			Artist: strings.TrimSpace(tr.Subtitle),
			Title:  title,
		})
	}
	return out, nil
}

func resolveYTMusicPlaylistURL(src string) string {
	s := strings.TrimSpace(src)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if s != "" && !strings.ContainsAny(s, " /") {
		return "https://music.youtube.com/playlist?list=" + url.QueryEscape(s)
	}
	return ""
}

func parseYTMusicPlaylistHTML(data []byte) ([]ImportEntry, error) {
	raw := string(data)
	if strings.HasPrefix(strings.TrimSpace(raw), "{") {
		var env struct {
			Entries []struct {
				Title  string `json:"title"`
				Track  string `json:"track"`
				Artist string `json:"artist"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(data, &env); err == nil && len(env.Entries) > 0 {
			var out []ImportEntry
			for _, e := range env.Entries {
				title := domain.FirstNonEmpty(e.Track, e.Title)
				if title == "" {
					continue
				}
				artist := strings.TrimSpace(e.Artist)
				if artist == "" {
					artist, title = splitArtistTitle(title)
				}
				out = append(out, ImportEntry{Artist: artist, Title: title})
			}
			return out, nil
		}
	}
	src := raw
	if m := ytInitialRe.FindStringSubmatch(raw); len(m) == 2 {
		src = m[1]
	}
	var out []ImportEntry
	seen := make(map[string]bool)
	for _, m := range ytMusicItemRe.FindAllStringSubmatch(src, -1) {
		txt := strings.TrimSpace(m[1])
		if txt == "" || seen[txt] {
			continue
		}
		seen[txt] = true
		artist, title := splitArtistTitle(txt)
		if title != "" {
			out = append(out, ImportEntry{Artist: artist, Title: title})
		}
	}
	return out, nil
}
