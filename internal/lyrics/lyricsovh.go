package lyrics

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	defaultLyricsOVHBaseURL = "https://api.lyrics.ovh"
	ovhHTTPTimeout          = 2500 * time.Millisecond
)

// OVHClient fetches plain lyrics from api.lyrics.ovh as a fallback provider.
type OVHClient struct {
	baseURL    string
	userAgent  string
	httpClient *http.Client
	budget     ProviderBudget
	limiter    *rate.Limiter
	now        func() time.Time

	mu           sync.Mutex
	blockedUntil time.Time
}

// OVHOption configures an OVHClient.
type OVHOption func(*OVHClient)

// WithOVHBaseURL overrides the Lyrics.ovh API root (used in tests).
func WithOVHBaseURL(raw string) OVHOption {
	return func(c *OVHClient) {
		if trimmed := strings.TrimRight(strings.TrimSpace(raw), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithOVHBudget attaches a shared ProviderBudget.
func WithOVHBudget(b ProviderBudget) OVHOption {
	return func(c *OVHClient) {
		c.budget = b
	}
}

// WithOVHRateLimiter overrides the default rate limiter.
func WithOVHRateLimiter(lim *rate.Limiter) OVHOption {
	return func(c *OVHClient) {
		if lim != nil {
			c.limiter = lim
		}
	}
}

// NewOVHClient constructs a rate-limited Lyrics.ovh plain-lyrics Fetcher.
func NewOVHClient(opts ...OVHOption) *OVHClient {
	c := &OVHClient{
		baseURL:    defaultLyricsOVHBaseURL,
		userAgent:  defaultUserAgent,
		httpClient: httpclient.NewClient(ovhHTTPTimeout),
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

type lyricsOVHResp struct {
	Lyrics string `json:"lyrics"`
}

// GetLyrics fetches plain lyrics for req.Artist and req.Title from Lyrics.ovh.
func (c *OVHClient) GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error) {
	artist := strings.TrimSpace(req.Artist)
	title := strings.TrimSpace(req.Title)
	if artist == "" || title == "" {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}

	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	c.mu.Lock()
	until := c.blockedUntil
	c.mu.Unlock()
	if wait := until.Sub(nowFn()); wait > 0 {
		return LookupResult{}, fmt.Errorf("lyricsovh in cooldown for %s", wait.Round(time.Second))
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return LookupResult{}, fmt.Errorf("lyricsovh rate limit: %w", err)
	}

	endpoint := fmt.Sprintf("%s/v1/%s/%s", c.baseURL, url.PathEscape(artist), url.PathEscape(title))
	var out lyricsOVHResp
	err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		URL: endpoint,
		Headers: map[string]string{
			"User-Agent": c.userAgent,
			"Accept":     "application/json",
		},
		MaxBytes: 1 << 20,
		Budget:   c.budget,
		Provider: ProviderLyricsOVH,
		Spacing:  500 * time.Millisecond,
	}, &out)
	if err != nil {
		var se *httpclient.HTTPStatusError
		if errors.As(err, &se) {
			if se.StatusCode == http.StatusNotFound || ((strings.Contains(artist, "/") || strings.Contains(title, "/")) && se.StatusCode == http.StatusBadRequest) {
				return LookupResult{Status: domain.LyricStatusNotFound}, nil
			}
			if se.IsForbidden() || se.IsRateLimited() || se.StatusCode == http.StatusServiceUnavailable {
				c.recordCooldown(nowFn(), se)
			}
			return LookupResult{}, fmt.Errorf("lyricsovh: %w", se)
		}
		return LookupResult{}, fmt.Errorf("lyricsovh: %w", err)
	}
	plain := strings.TrimSpace(out.Lyrics)
	if plain == "" {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}
	return LookupResult{
		Status:      domain.LyricStatusPlain,
		PlainLyrics: plain,
	}, nil
}

func (c *OVHClient) recordCooldown(now time.Time, se *httpclient.HTTPStatusError) {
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
