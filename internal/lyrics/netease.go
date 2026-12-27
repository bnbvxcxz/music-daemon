package lyrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

const (
	defaultNetEaseBaseURL = "https://music.163.com/api"
	netEaseDurTolMS       = 7000
)

// NetEaseClient fetches synced and plain lyrics from NetEase Cloud Music's public API.
type NetEaseClient struct {
	baseURL    string
	userAgent  string
	httpClient *http.Client
	budget     ProviderBudget
	limiter    *rate.Limiter
	now        func() time.Time

	mu           sync.Mutex
	blockedUntil time.Time
}

// NetEaseOption configures a NetEaseClient.
type NetEaseOption func(*NetEaseClient)

// WithNetEaseBaseURL overrides the NetEase API root (used in tests).
func WithNetEaseBaseURL(raw string) NetEaseOption {
	return func(c *NetEaseClient) {
		if trimmed := strings.TrimRight(strings.TrimSpace(raw), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithNetEaseBudget attaches a shared ProviderBudget.
func WithNetEaseBudget(b ProviderBudget) NetEaseOption {
	return func(c *NetEaseClient) {
		c.budget = b
	}
}

// WithNetEaseRateLimiter overrides the default rate limiter.
func WithNetEaseRateLimiter(lim *rate.Limiter) NetEaseOption {
	return func(c *NetEaseClient) {
		if lim != nil {
			c.limiter = lim
		}
	}
}

// NewNetEaseClient constructs a rate-limited NetEase lyrics Fetcher.
func NewNetEaseClient(opts ...NetEaseOption) *NetEaseClient {
	c := &NetEaseClient{
		baseURL:    defaultNetEaseBaseURL,
		userAgent:  defaultUserAgent,
		httpClient: httpclient.NewClient(defaultHTTPTimeout),
		limiter:    rate.NewLimiter(rate.Every(750*time.Millisecond), 1),
		now:        time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

type netEaseSearchResp struct {
	Result struct {
		Songs []netEaseSong `json:"songs"`
	} `json:"result"`
}

type netEaseSong struct {
	ID       int64 `json:"id"`
	Duration int   `json:"duration"`
	Name     string
	Artists  []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

type netEaseLyricResp struct {
	LRC struct {
		Lyric string `json:"lyric"`
	} `json:"lrc"`
	KLyric struct {
		Lyric string `json:"lyric"`
	} `json:"klyric"`
}

// GetLyrics searches NetEase for matching songs and retrieves synced or plain lyrics.
func (c *NetEaseClient) GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error) {
	artist := strings.TrimSpace(req.Artist)
	title := strings.TrimSpace(req.Title)
	if artist == "" || title == "" {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}

	searchQ := url.Values{}
	searchQ.Set("s", artist+" "+title)
	searchQ.Set("type", "1")
	searchQ.Set("limit", "5")
	var sr netEaseSearchResp
	found, err := c.getJSON(ctx, "search", c.baseURL+"/search/get?"+searchQ.Encode(), &sr)
	if err != nil || !found {
		return LookupResult{Status: domain.LyricStatusNotFound}, err
	}

	songID := pickNetEaseSong(sr.Result.Songs, req)
	if songID == 0 {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}

	lyrURL := fmt.Sprintf("%s/song/lyric?id=%d&lv=1&kv=1&tv=-1", c.baseURL, songID)
	var lr netEaseLyricResp
	found, err = c.getJSON(ctx, "lyric", lyrURL, &lr)
	if err != nil || !found {
		return LookupResult{Status: domain.LyricStatusNotFound}, err
	}
	return classifyNetEaseLyric(lr), nil
}

func pickNetEaseSong(songs []netEaseSong, req LookupRequest) int64 {
	var fallbackID int64
	for _, song := range songs {
		if song.ID <= 0 {
			continue
		}
		if req.DurationMS > 0 && song.Duration > 0 {
			if math.Abs(float64(song.Duration-req.DurationMS)) > netEaseDurTolMS {
				continue
			}
		}
		if len(song.Artists) == 0 || !netEaseArtistMatches(song.Artists, req.Artist) {
			continue
		}
		if strings.TrimSpace(song.Name) == "" {
			continue
		}
		if matcher.MatchEquivalent(song.Name, req.Title) {
			return song.ID
		}
		if fallbackID == 0 && containsWordBoundaryText(song.Name, req.Title) {
			fallbackID = song.ID
		}
	}
	return fallbackID
}

func netEaseArtistMatches(artists []struct {
	Name string `json:"name"`
}, want string,
) bool {
	for _, a := range artists {
		if strings.TrimSpace(a.Name) == "" {
			continue
		}
		if matcher.MatchEquivalent(a.Name, want) || containsWordBoundaryText(a.Name, want) || containsWordBoundaryText(want, a.Name) {
			return true
		}
	}
	return false
}

func containsWordBoundaryText(haystack, needle string) bool {
	nh := matcher.NormalizeText(haystack)
	nn := matcher.NormalizeText(needle)
	if nh == "" || nn == "" {
		return false
	}
	return nh == nn || strings.Contains(" "+nh+" ", " "+nn+" ")
}

func classifyNetEaseLyric(lr netEaseLyricResp) LookupResult {
	for _, cand := range []string{strings.TrimSpace(lr.KLyric.Lyric), strings.TrimSpace(lr.LRC.Lyric)} {
		if cand == "" {
			continue
		}
		parsed, ok := ParseLRC(cand)
		if !ok {
			continue
		}
		if parsed.Synced {
			return LookupResult{
				Status:       domain.LyricStatusSynced,
				SyncedLyrics: cand,
				PlainLyrics:  parsed.PlainText(),
			}
		}
		return LookupResult{
			Status:      domain.LyricStatusPlain,
			PlainLyrics: cand,
		}
	}
	return LookupResult{Status: domain.LyricStatusNotFound}
}

func (c *NetEaseClient) getJSON(ctx context.Context, op, endpoint string, dst any) (bool, error) {
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	c.mu.Lock()
	until := c.blockedUntil
	c.mu.Unlock()
	if wait := until.Sub(nowFn()); wait > 0 {
		return false, fmt.Errorf("netease in cooldown for %s", wait.Round(time.Second))
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return false, fmt.Errorf("netease rate limit: %w", err)
	}
	err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		URL: endpoint,
		Headers: map[string]string{
			"User-Agent": c.userAgent,
			"Referer":    "https://music.163.com/",
			"Accept":     "application/json",
		},
		MaxBytes: 2 << 20,
		Budget:   c.budget,
		Provider: ProviderNetEase,
		Spacing:  500 * time.Millisecond,
	}, dst)
	if err == nil {
		return true, nil
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		if se.StatusCode == http.StatusNotFound {
			return false, nil
		}
		if se.IsForbidden() || se.IsRateLimited() || se.StatusCode == http.StatusServiceUnavailable {
			c.recordCooldown(nowFn(), se)
		}
		return false, fmt.Errorf("netease %s: %w", op, se)
	}
	return false, fmt.Errorf("netease %s: %w", op, err)
}

func (c *NetEaseClient) recordCooldown(now time.Time, se *httpclient.HTTPStatusError) {
	if se == nil {
		return
	}
	wait := 30 * time.Second
	if se.IsForbidden() {
		wait = 15 * time.Minute
	} else if ra, ok := se.RetryAfter(); ok && ra > 0 {
		wait = ra
	}
	until := now.Add(wait)
	c.mu.Lock()
	if until.After(c.blockedUntil) {
		c.blockedUntil = until
	}
	c.mu.Unlock()
}
