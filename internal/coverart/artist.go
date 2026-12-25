package coverart

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

// ArtistImageCandidate represents an artist artwork candidate with optional kind and dimensions.
type ArtistImageCandidate struct {
	URL    string
	Kind   string
	Width  int
	Height int
}

// RankArtistImageKind returns the priority rank for an artist image kind (lower is preferred).
func RankArtistImageKind(kind string) int {
	low := strings.ToLower(strings.TrimSpace(kind))
	switch {
	case strings.Contains(low, "poster"):
		return 1
	case low == "artist":
		return 2
	case strings.Contains(low, "thumb"):
		return 3
	case strings.Contains(low, "fanart"):
		return 4
	case strings.Contains(low, "background"):
		return 5
	case strings.Contains(low, "banner"):
		return 6
	case strings.Contains(low, "clearlogo") || strings.Contains(low, "logo"):
		return 7
	default:
		return 8
	}
}

// SortArtistImageCandidates filters candidates by dimension/aspect-ratio sanity checks
// and orders them by preferred artist image kind.
func SortArtistImageCandidates(cands []ArtistImageCandidate, cfg Config) []ArtistImageCandidate {
	filtered := make([]ArtistImageCandidate, 0, len(cands))
	for _, c := range cands {
		if strings.TrimSpace(c.URL) == "" {
			continue
		}
		if !passesQualityFilter(Candidate{Width: c.Width, Height: c.Height}, cfg) {
			continue
		}
		filtered = append(filtered, c)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return RankArtistImageKind(filtered[i].Kind) < RankArtistImageKind(filtered[j].Kind)
	})
	return filtered
}

// FetchArtistPhoto queries Fanart.tv, direct image/Wikimedia relations, and Deezer
// for a clean artist portrait, honoring ProviderBudget and failing fast on 403/SSRF errors.
func FetchArtistPhoto(
	ctx context.Context,
	client *http.Client,
	budget httpclient.ProviderBudget,
	artistMBID, artistName string,
	cfg Config,
	relationImageURLs []string,
) ([]byte, string) {
	if client == nil {
		client = httpclient.NewSafeClient(0)
	}
	mbid := domain.NormalizeMBID(artistMBID)

	// 1. Fanart.tv artist endpoints when API key and artist MBID are available.
	if cfg.FanartTVAPIKey != "" && domain.IsValidMBID(mbid) {
		if raw, ext := fetchFanartArtistPhoto(ctx, client, budget, mbid, cfg.FanartTVAPIKey); len(raw) > 0 {
			return raw, ext
		}
	}

	// 2. MusicBrainz direct image / Wikimedia Commons relation URLs.
	for _, rawURL := range relationImageURLs {
		imgURL := resolveArtistRelationImageURL(ctx, client, rawURL)
		if imgURL == "" {
			continue
		}
		if raw, ext := downloadSafeImageBytes(ctx, client, imgURL); len(raw) > 0 {
			return raw, ext
		}
	}

	// 3. Deezer artist search fallback (public artist portrait endpoint).
	if name := strings.TrimSpace(artistName); name != "" {
		if raw, ext := fetchDeezerArtistPhoto(ctx, client, budget, name); len(raw) > 0 {
			return raw, ext
		}
	}

	return nil, ""
}

func fetchFanartArtistPhoto(ctx context.Context, client *http.Client, budget httpclient.ProviderBudget, mbid, apiKey string) ([]byte, string) {
	endpoint := "https://webservice.fanart.tv/v3/music/" + url.PathEscape(mbid) + "?api_key=" + url.QueryEscape(strings.TrimSpace(apiKey))
	type fanartEntry struct {
		URL string `json:"url"`
	}
	var doc struct {
		Posters     []fanartEntry `json:"artistposter"`
		Thumbs      []fanartEntry `json:"artistthumb"`
		Fanart      []fanartEntry `json:"fanart"`
		Backgrounds []fanartEntry `json:"artistbackground"`
		Banners     []fanartEntry `json:"musicbanner"`
		HDLogos     []fanartEntry `json:"hdmusiclogo"`
		Logos       []fanartEntry `json:"musiclogo"`
	}
	if err := httpclient.DoJSON(ctx, client, httpclient.JSONRequest{
		URL:      endpoint,
		Provider: "fanart",
		Budget:   budget,
		Spacing:  500 * time.Millisecond,
		Headers:  map[string]string{"User-Agent": httpclient.DefaultUserAgent, "Accept": "application/json"},
		MaxBytes: 2 << 20,
	}, &doc); err != nil {
		return nil, ""
	}
	var cands []ArtistImageCandidate
	appendKind := func(kind string, entries []fanartEntry) {
		for _, e := range entries {
			if u := strings.TrimSpace(e.URL); u != "" {
				cands = append(cands, ArtistImageCandidate{URL: u, Kind: kind})
			}
		}
	}
	appendKind("poster", doc.Posters)
	appendKind("thumb", doc.Thumbs)
	appendKind("fanart", doc.Fanart)
	appendKind("background", doc.Backgrounds)
	appendKind("banner", doc.Banners)
	appendKind("logo", doc.HDLogos)
	appendKind("logo", doc.Logos)

	for _, c := range SortArtistImageCandidates(cands, Config{}) {
		if raw, ext := downloadSafeImageBytes(ctx, client, c.URL); len(raw) > 0 {
			return raw, ext
		}
	}
	return nil, ""
}

func fetchDeezerArtistPhoto(ctx context.Context, client *http.Client, budget httpclient.ProviderBudget, artistName string) ([]byte, string) {
	endpoint := "https://api.deezer.com/search/artist?q=" + url.QueryEscape(artistName) + "&limit=3"
	var doc struct {
		Data []struct {
			Name       string `json:"name"`
			PictureXL  string `json:"picture_xl"`
			PictureBig string `json:"picture_big"`
		} `json:"data"`
	}
	if err := httpclient.DoJSON(ctx, client, httpclient.JSONRequest{
		URL:      endpoint,
		Provider: "deezer",
		Budget:   budget,
		Spacing:  500 * time.Millisecond,
		Headers:  map[string]string{"User-Agent": httpclient.DefaultUserAgent, "Accept": "application/json"},
		MaxBytes: 2 << 20,
	}, &doc); err != nil {
		return nil, ""
	}
	for _, a := range doc.Data {
		if !coverMatchArtistAlbum(artistName, "", a.Name, "") {
			continue
		}
		pic := domain.FirstNonEmpty(a.PictureXL, a.PictureBig)
		if pic == "" || strings.Contains(pic, "/artist//") {
			continue
		}
		if raw, ext := downloadSafeImageBytes(ctx, client, pic); len(raw) > 0 {
			return raw, ext
		}
	}
	return nil, ""
}

func resolveArtistRelationImageURL(ctx context.Context, client *http.Client, rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if (host == "upload.wikimedia.org" || strings.HasSuffix(host, ".wikimedia.org") && strings.Contains(u.Path, "/commons/")) && !strings.Contains(u.Path, "/wiki/") {
		return rawURL
	}
	if strings.HasSuffix(host, "commons.wikimedia.org") && strings.Contains(u.Path, "/wiki/File:") {
		title := strings.TrimPrefix(u.Path, "/wiki/")
		apiURL := "https://commons.wikimedia.org/w/api.php?action=query&prop=imageinfo&iiprop=url&format=json&titles=" + url.QueryEscape(title)
		var resp struct {
			Query struct {
				Pages map[string]struct {
					ImageInfo []struct {
						URL string `json:"url"`
					} `json:"imageinfo"`
				} `json:"pages"`
			} `json:"query"`
		}
		if doGetJSON(ctx, client, apiURL, "", &resp) == nil {
			for _, page := range resp.Query.Pages {
				if len(page.ImageInfo) > 0 && page.ImageInfo[0].URL != "" {
					return page.ImageInfo[0].URL
				}
			}
		}
	}
	return ""
}

func downloadSafeImageBytes(ctx context.Context, client *http.Client, rawURL string) ([]byte, string) {
	raw, ext, err := FetchRemoteImage(ctx, client, rawURL, FetchImageOptions{
		MaxBytes:  MaxRemoteImageBytes,
		MaxPixels: MaxImagePixels,
	})
	if err != nil {
		return nil, ""
	}
	return raw, ext
}
