package coverart

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const maxArtistPhotoBytes = 8 << 20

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
	var doc struct {
		Thumbs []struct {
			URL string `json:"url"`
		} `json:"artistthumb"`
		Backgrounds []struct {
			URL string `json:"url"`
		} `json:"artistbackground"`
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
	var cands []string
	for _, t := range doc.Thumbs {
		if u := strings.TrimSpace(t.URL); u != "" {
			cands = append(cands, u)
		}
	}
	for _, b := range doc.Backgrounds {
		if u := strings.TrimSpace(b.URL); u != "" {
			cands = append(cands, u)
		}
	}
	for _, u := range cands {
		if raw, ext := downloadSafeImageBytes(ctx, client, u); len(raw) > 0 {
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
	if _, err := httpclient.ValidateExternalURL(rawURL); err != nil {
		return nil, ""
	}
	raw, err := httpclient.DoBytes(ctx, client, httpclient.JSONRequest{
		URL:      rawURL,
		Headers:  map[string]string{"User-Agent": httpclient.DefaultUserAgent, "Accept": "image/*,*/*;q=0.8"},
		MaxBytes: maxArtistPhotoBytes,
	})
	if err != nil || len(raw) < 128 {
		return nil, ""
	}
	ct := strings.ToLower(http.DetectContentType(raw))
	switch {
	case strings.Contains(ct, "png"):
		return raw, ".png"
	case strings.Contains(ct, "webp"):
		return raw, ".webp"
	case strings.HasPrefix(ct, "image/"):
		return raw, ".jpg"
	default:
		return nil, ""
	}
}
