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
	"strconv"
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
	acquired, err := store.RunWithRefreshLease(ctx, w.st, "sync-import-lists", store.NewLeaseOwnerID("worker"), 5*time.Minute, time.Minute, func(leaseCtx context.Context) error {
		return w.syncAllImportListsLocked(leaseCtx)
	})
	if err != nil {
		return err
	}
	if !acquired {
		domain.Debugf("worker: import list sync skipped (lease held)")
	}
	return nil
}

func (w *Worker) syncAllImportListsLocked(ctx context.Context) error {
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
		listHC, err := selectImportListHTTPClient(l, hc)
		if err != nil {
			if w.st.HasDB() && l.ID > 0 {
				_ = w.st.Wanted().UpdateImportListSync(ctx, l.ID, err.Error(), false)
			}
			continue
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
			_ = st.Wanted().UpdateWantedStatus(ctx, wantedID, domain.WantedStatusFailed, err.Error())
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

func selectImportListHTTPClient(list ImportList, safeHC *http.Client) (*http.Client, error) {
	if safeHC == nil {
		safeHC = httpclient.NewSafeClient(20 * time.Second)
	}
	if !strings.EqualFold(strings.TrimSpace(list.Kind), "listenbrainz") || strings.TrimSpace(list.BaseURL) == "" {
		return safeHC, nil
	}
	uBase, err := url.Parse(strings.TrimSpace(list.BaseURL))
	if err != nil || (uBase.Scheme != "http" && uBase.Scheme != "https") || uBase.Host == "" {
		return nil, fmt.Errorf("invalid listenbrainz base URL %q", list.BaseURL)
	}
	targetURL := ResolveListenBrainzURL(list.BaseURL, list.Source)
	uTarget, err := url.Parse(targetURL)
	if err != nil || (uTarget.Scheme != "http" && uTarget.Scheme != "https") || uTarget.Host == "" {
		return nil, fmt.Errorf("invalid listenbrainz target URL %q", targetURL)
	}
	// Only bypass SSRF safe client for the exact configured ListenBrainz BaseURL origin.
	if strings.EqualFold(uTarget.Scheme, uBase.Scheme) && strings.EqualFold(uTarget.Host, uBase.Host) {
		return httpclient.NewClient(20 * time.Second), nil
	}
	return safeHC, nil
}

// FetchImportListEntries performs FetchImportListEntries.
func FetchImportListEntries(ctx context.Context, list ImportList, hc *http.Client) ([]ImportEntry, error) {
	if hc == nil {
		var err error
		hc, err = selectImportListHTTPClient(list, nil)
		if err != nil {
			return nil, err
		}
	}
	src := strings.TrimSpace(list.Source)
	if src == "" {
		return nil, fmt.Errorf("import list source is empty")
	}
	switch strings.ToLower(strings.TrimSpace(list.Kind)) {
	case "listenbrainz":
		return fetchListenBrainzEntries(ctx, hc, ResolveListenBrainzURL(list.BaseURL, src))
	case "lastfm":
		if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
			return nil, fmt.Errorf("lastfm source must be an http(s) RSS or API JSON URL")
		}
		return fetchLastFMEntries(ctx, hc, src)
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
		return fetchDeezerEntries(ctx, hc, apiURL)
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

const maxImportListPages = 5

func checkJSONErrorEnvelope(data []byte) error {
	var env struct {
		Error   any    `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &env) != nil {
		return nil //nolint:nilerr // non-JSON responses are validated by downstream format parsers
	}
	switch v := env.Error.(type) {
	case nil:
		return nil
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		if env.Message != "" {
			return fmt.Errorf("upstream error: %s (%s)", v, env.Message)
		}
		return fmt.Errorf("upstream error: %s", v)
	case bool:
		if !v {
			return nil
		}
		return fmt.Errorf("upstream error: %s", domain.FirstNonEmpty(env.Message, "true"))
	default:
		if env.Message != "" {
			return fmt.Errorf("upstream error: %s (%v)", env.Message, v)
		}
		return fmt.Errorf("upstream error: %v", v)
	}
}

func withQueryParam(rawURL, key, val string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}
	q := u.Query()
	q.Set(key, val)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func fetchListenBrainzEntries(ctx context.Context, hc *http.Client, baseTarget string) ([]ImportEntry, error) {
	var all []ImportEntry
	curURL := baseTarget
	var prevMaxTS int64
	for page := 0; page < maxImportListPages; page++ {
		body, err := fetchURLBytes(ctx, hc, curURL)
		if err != nil {
			if page > 0 {
				break
			}
			return nil, err
		}
		entries, minTS, err := parseListenBrainzPage(body)
		if err != nil {
			if page > 0 {
				break
			}
			return nil, err
		}
		all = append(all, entries...)
		if len(entries) == 0 || minTS <= 0 || (prevMaxTS > 0 && minTS >= prevMaxTS) {
			break
		}
		prevMaxTS = minTS
		nextURL, qErr := withQueryParam(baseTarget, "max_ts", strconv.FormatInt(minTS, 10))
		if qErr != nil {
			break
		}
		curURL = nextURL
	}
	return all, nil //nolint:nilerr // return partial pages collected before pagination error
}

func parseListenBrainzPage(data []byte) ([]ImportEntry, int64, error) {
	if err := checkJSONErrorEnvelope(data); err != nil {
		return nil, 0, fmt.Errorf("listenbrainz: %w", err)
	}
	var env struct {
		Payload *struct {
			Listens []struct {
				ListenedAt    int64 `json:"listened_at"`
				TrackMetadata struct {
					ArtistName     string `json:"artist_name"`
					TrackName      string `json:"track_name"`
					AdditionalInfo struct {
						RecordingMBID string `json:"recording_mbid"`
					} `json:"additional_info"`
					MBIDMapping struct {
						RecordingMBID string `json:"recording_mbid"`
					} `json:"mbid_mapping"`
				} `json:"track_metadata"`
			} `json:"listens"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, 0, fmt.Errorf("parse listenbrainz json: %w", err)
	}
	if env.Payload == nil {
		return nil, 0, fmt.Errorf("listenbrainz response missing payload")
	}
	var out []ImportEntry
	var minTS int64
	for _, l := range env.Payload.Listens {
		if l.ListenedAt > 0 && (minTS == 0 || l.ListenedAt < minTS) {
			minTS = l.ListenedAt
		}
		title := strings.TrimSpace(l.TrackMetadata.TrackName)
		if title == "" {
			continue
		}
		recMBID := domain.FirstNonEmpty(
			strings.TrimSpace(l.TrackMetadata.AdditionalInfo.RecordingMBID),
			strings.TrimSpace(l.TrackMetadata.MBIDMapping.RecordingMBID),
		)
		out = append(out, ImportEntry{
			Artist:        strings.TrimSpace(l.TrackMetadata.ArtistName),
			Title:         title,
			RecordingMBID: recMBID,
		})
	}
	return out, minTS, nil
}

func fetchLastFMEntries(ctx context.Context, hc *http.Client, baseTarget string) ([]ImportEntry, error) {
	var all []ImportEntry
	curURL := baseTarget
	for page := 1; page <= maxImportListPages; page++ {
		body, err := fetchURLBytes(ctx, hc, curURL)
		if err != nil {
			if page > 1 {
				break
			}
			return nil, err
		}
		entries, curPage, totalPages, isJSON, err := parseLastFMPage(body)
		if err != nil {
			if page > 1 {
				break
			}
			return nil, err
		}
		all = append(all, entries...)
		if !isJSON || totalPages <= curPage || curPage <= 0 {
			break
		}
		nextURL, qErr := withQueryParam(baseTarget, "page", strconv.Itoa(curPage+1))
		if qErr != nil {
			break
		}
		curURL = nextURL
	}
	return all, nil //nolint:nilerr // return partial pages collected before pagination error
}

func parseLastFMResponse(data []byte) ([]ImportEntry, error) {
	entries, _, _, _, err := parseLastFMPage(data)
	return entries, err
}

func parseLastFMPage(data []byte) ([]ImportEntry, int, int, bool, error) {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") {
		return parseLastFMJSONPage(data)
	}
	if !strings.Contains(strings.ToLower(trimmed), "<rss") {
		return nil, 0, 0, false, fmt.Errorf("lastfm response is neither JSON nor RSS")
	}
	return parseLastFMRSSPage(data)
}

func parseLastFMJSONPage(data []byte) ([]ImportEntry, int, int, bool, error) {
	if err := checkJSONErrorEnvelope(data); err != nil {
		return nil, 0, 0, true, fmt.Errorf("lastfm: %w", err)
	}
	type lfmAttr struct {
		NowPlaying string `json:"nowplaying"`
	}
	type lfmPageAttr struct {
		Page       string `json:"page"`
		TotalPages string `json:"totalPages"`
	}
	var env struct {
		RecentTracks *struct {
			Attr  lfmPageAttr `json:"@attr"`
			Track []struct {
				Name   string  `json:"name"`
				MBID   string  `json:"mbid"`
				Attr   lfmAttr `json:"@attr"`
				Artist struct {
					Text string `json:"#text"`
					Name string `json:"name"`
				} `json:"artist"`
			} `json:"track"`
		} `json:"recenttracks"`
		TopTracks *struct {
			Attr  lfmPageAttr `json:"@attr"`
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
		return nil, 0, 0, true, fmt.Errorf("parse lastfm json: %w", err)
	}
	if env.RecentTracks == nil && env.TopTracks == nil {
		return nil, 0, 0, true, fmt.Errorf("lastfm json missing recenttracks/toptracks")
	}
	var out []ImportEntry
	var curPage, totalPages int
	if env.RecentTracks != nil {
		curPage, _ = strconv.Atoi(strings.TrimSpace(env.RecentTracks.Attr.Page))
		totalPages, _ = strconv.Atoi(strings.TrimSpace(env.RecentTracks.Attr.TotalPages))
		for _, t := range env.RecentTracks.Track {
			if strings.EqualFold(strings.TrimSpace(t.Attr.NowPlaying), "true") || t.Name == "" {
				continue
			}
			artist := domain.FirstNonEmpty(strings.TrimSpace(t.Artist.Text), strings.TrimSpace(t.Artist.Name))
			out = append(out, ImportEntry{Artist: artist, Title: strings.TrimSpace(t.Name), RecordingMBID: strings.TrimSpace(t.MBID)})
		}
	}
	if env.TopTracks != nil {
		if curPage == 0 {
			curPage, _ = strconv.Atoi(strings.TrimSpace(env.TopTracks.Attr.Page))
			totalPages, _ = strconv.Atoi(strings.TrimSpace(env.TopTracks.Attr.TotalPages))
		}
		for _, t := range env.TopTracks.Track {
			if t.Name != "" {
				out = append(out, ImportEntry{Artist: strings.TrimSpace(t.Artist.Name), Title: strings.TrimSpace(t.Name), RecordingMBID: strings.TrimSpace(t.MBID)})
			}
		}
	}
	return out, curPage, totalPages, true, nil
}

func parseLastFMRSSPage(data []byte) ([]ImportEntry, int, int, bool, error) {
	var rss struct {
		Channel struct {
			Items []struct {
				Title string `xml:"title"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(data, &rss); err != nil {
		return nil, 0, 0, false, fmt.Errorf("parse lastfm rss: %w", err)
	}
	var out []ImportEntry
	for _, it := range rss.Channel.Items {
		if a, t := splitArtistTitle(it.Title); t != "" {
			out = append(out, ImportEntry{Artist: a, Title: t})
		}
	}
	return out, 1, 1, false, nil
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
	deezerIDRe  = regexp.MustCompile(`(\d{4,})`)
	spotifyIDRe = regexp.MustCompile(`(?:playlist[/:])([A-Za-z0-9]{10,})`)
	nextDataRe  = regexp.MustCompile(`(?s)<script[^>]*id="__NEXT_DATA__"[^>]*>(.*?)</script>`)
	ytInitialRe = regexp.MustCompile(`(?s)var ytInitialData\s*=\s*(\{.*?\});\s*</script>`)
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

func fetchDeezerEntries(ctx context.Context, hc *http.Client, startURL string) ([]ImportEntry, error) {
	var all []ImportEntry
	curURL := startURL
	for page := 0; page < maxImportListPages && curURL != ""; page++ {
		body, err := fetchURLBytes(ctx, hc, curURL)
		if err != nil {
			if page > 0 {
				break
			}
			return nil, err
		}
		entries, nextURL, err := parseDeezerPlaylistPage(body)
		if err != nil {
			if page > 0 {
				break
			}
			return nil, err
		}
		all = append(all, entries...)
		curURL = strings.TrimSpace(nextURL)
	}
	return all, nil
}

func parseDeezerPlaylistJSON(data []byte) ([]ImportEntry, error) {
	entries, _, err := parseDeezerPlaylistPage(data)
	return entries, err
}

func parseDeezerPlaylistPage(data []byte) ([]ImportEntry, string, error) {
	if err := checkJSONErrorEnvelope(data); err != nil {
		return nil, "", fmt.Errorf("deezer: %w", err)
	}
	var env struct {
		Data []struct {
			Title  string `json:"title"`
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"data"`
		Next string `json:"next"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, "", fmt.Errorf("parse deezer playlist json: %w", err)
	}
	if env.Data == nil {
		return nil, "", fmt.Errorf("deezer playlist response missing data")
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
	return out, env.Next, nil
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
	raw := strings.TrimSpace(string(data))
	if strings.HasPrefix(raw, "{") {
		if err := checkJSONErrorEnvelope(data); err != nil {
			return nil, fmt.Errorf("ytmusic: %w", err)
		}
		var env struct {
			Entries []struct {
				Title  string `json:"title"`
				Track  string `json:"track"`
				Artist string `json:"artist"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(data, &env); err != nil {
			return nil, fmt.Errorf("parse ytmusic json: %w", err)
		}
		if env.Entries == nil {
			return nil, fmt.Errorf("ytmusic json missing entries")
		}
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

	m := ytInitialRe.FindStringSubmatch(raw)
	if len(m) < 2 {
		return nil, fmt.Errorf("ytmusic playlist page missing ytInitialData")
	}
	var root any
	if err := json.Unmarshal([]byte(m[1]), &root); err != nil {
		return nil, fmt.Errorf("parse ytInitialData json: %w", err)
	}
	var out []ImportEntry
	seen := make(map[string]bool)
	walkYTInitialRenderers(root, func(artist, title string) {
		title = strings.TrimSpace(title)
		artist = strings.TrimSpace(artist)
		if title == "" {
			return
		}
		if artist == "" {
			artist, title = splitArtistTitle(title)
		}
		key := strings.ToLower(artist + "\x00" + title)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, ImportEntry{Artist: artist, Title: title})
	})
	return out, nil
}

func ytRunsText(node any) string {
	m, ok := node.(map[string]any)
	if !ok {
		return ""
	}
	if simple, ok := m["simpleText"].(string); ok && strings.TrimSpace(simple) != "" {
		return strings.TrimSpace(simple)
	}
	runs, ok := m["runs"].([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, r := range runs {
		if rm, ok := r.(map[string]any); ok {
			if txt, ok := rm["text"].(string); ok {
				sb.WriteString(txt)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func ytFlexColumnText(cols []any, idx int) string {
	if idx < 0 || idx >= len(cols) {
		return ""
	}
	col, ok := cols[idx].(map[string]any)
	if !ok {
		return ""
	}
	fc, ok := col["musicResponsiveListItemFlexColumnRenderer"].(map[string]any)
	if !ok {
		return ""
	}
	return ytRunsText(fc["text"])
}

func emitYTRendererNode(v map[string]any, emit func(artist, title string)) {
	if r, ok := v["musicResponsiveListItemRenderer"].(map[string]any); ok {
		if cols, ok := r["flexColumns"].([]any); ok && len(cols) > 0 {
			if title := ytFlexColumnText(cols, 0); title != "" {
				emit(ytFlexColumnText(cols, 1), title)
			}
		}
	}
	if r, ok := v["playlistVideoRenderer"].(map[string]any); ok {
		if title := ytRunsText(r["title"]); title != "" {
			emit(domain.FirstNonEmpty(ytRunsText(r["shortBylineText"]), ytRunsText(r["longBylineText"])), title)
		}
	}
	if r, ok := v["musicTwoRowItemRenderer"].(map[string]any); ok {
		if title := ytRunsText(r["title"]); title != "" {
			emit(ytRunsText(r["subtitle"]), title)
		}
	}
}

func walkYTInitialRenderers(node any, emit func(artist, title string)) {
	switch v := node.(type) {
	case []any:
		for _, item := range v {
			walkYTInitialRenderers(item, emit)
		}
	case map[string]any:
		emitYTRendererNode(v, emit)
		for _, child := range v {
			walkYTInitialRenderers(child, emit)
		}
	}
}
