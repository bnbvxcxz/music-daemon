// Package lyrics implements a rate-limited LRCLIB client and read-only-safe
// .lrc sidecar writer with lyric_status and cooldown tracking.
package lyrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

const (
	defaultLRCLIBBaseURL = "https://lrclib.net/api"
	defaultUserAgent     = "music-daemon/0.1.0 ( https://github.com/bnbvxcxz/music-daemon )"
	defaultHTTPTimeout   = 6 * time.Second
	searchDurationTolSec = 5.0
)

// LookupRequest describes a track query to LRCLIB.
type LookupRequest struct {
	Artist      string
	Title       string
	Album       string
	DurationMS  int
	UpgradeMode bool
}

// LookupResult holds the normalized LRCLIB response and derived LyricStatus.
type LookupResult struct {
	Status       domain.LyricStatus
	SyncedLyrics string
	PlainLyrics  string
	Instrumental bool
}

// Fetcher is the narrow I/O boundary for fetching lyrics from LRCLIB.
type Fetcher interface {
	GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error)
}

// Client is a process-wide rate-limited LRCLIB HTTP client with an in-memory cache.
const (
	lrclibMaxCacheEntries = 1024
	lrclibHitTTL          = 24 * time.Hour
	lrclibNotFoundTTL     = 1 * time.Hour
)

type cachedLyricEntry struct {
	result    LookupResult
	expiresAt time.Time
}

// ProviderBudget represents ProviderBudget data.
type ProviderBudget = httpclient.ProviderBudget

// Client represents Client data.
type Client struct {
	baseURL    string
	userAgent  string
	httpClient *http.Client
	budget     ProviderBudget
	limiter    *rate.Limiter
	now        func() time.Time

	mu           sync.Mutex
	cache        map[string]cachedLyricEntry
	blockedUntil time.Time
}

// Option configures an LRCLIB Client.
type Option func(*Client)

// WithBaseURL overrides the LRCLIB API root (used by httptest fixtures).
func WithBaseURL(raw string) Option {
	return func(c *Client) {
		if trimmed := strings.TrimRight(strings.TrimSpace(raw), "/"); trimmed != "" {
			c.baseURL = trimmed
		}
	}
}

// WithUserAgent sets the User-Agent header sent to LRCLIB.
func WithUserAgent(ua string) Option {
	return func(c *Client) {
		if trimmed := strings.TrimSpace(ua); trimmed != "" {
			c.userAgent = trimmed
		}
	}
}

// WithHTTPClient injects a custom *http.Client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRateLimiter overrides the default rate limiter (useful in offline tests).
func WithRateLimiter(lim *rate.Limiter) Option {
	return func(c *Client) {
		if lim != nil {
			c.limiter = lim
		}
	}
}

// WithProviderBudget attaches a persistent upstream rate-limit budget.
func WithProviderBudget(b ProviderBudget) Option {
	return func(c *Client) {
		c.budget = b
	}
}

// NewClient performs NewClient.
func NewClient(opts ...Option) *Client {
	c := &Client{
		baseURL:    defaultLRCLIBBaseURL,
		userAgent:  defaultUserAgent,
		httpClient: httpclient.NewClient(defaultHTTPTimeout),
		limiter:    rate.NewLimiter(rate.Every(500*time.Millisecond), 2),
		now:        time.Now,
		cache:      make(map[string]cachedLyricEntry),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

type lrclibTrack struct {
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	Instrumental bool    `json:"instrumental"`
	Duration     float64 `json:"duration"`
	PlainLyrics  string  `json:"plainLyrics"`
	SyncedLyrics string  `json:"syncedLyrics"`
}

// GetLyrics queries LRCLIB /api/get first using the tagged audio duration, falling back
// to /api/search (+/- 5s duration tolerance) on 404 or empty responses.
func (c *Client) GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error) {
	artist := strings.TrimSpace(req.Artist)
	title := strings.TrimSpace(req.Title)
	album := strings.TrimSpace(req.Album)
	if artist == "" || title == "" {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}

	durSec := 0
	if req.DurationMS > 0 {
		durSec = int(math.Round(float64(req.DurationMS) / 1000.0))
	}

	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	cacheKey := fmt.Sprintf("%s|%s|%s|%d",
		strings.ToLower(norm.NFC.String(artist)),
		strings.ToLower(norm.NFC.String(title)),
		strings.ToLower(norm.NFC.String(album)),
		durSec,
	)
	c.mu.Lock()
	if cached, ok := c.cache[cacheKey]; ok {
		if now.Before(cached.expiresAt) {
			c.mu.Unlock()
			return cached.result, nil
		}
		delete(c.cache, cacheKey)
	}
	c.mu.Unlock()

	res, found, err := c.fetchGet(ctx, artist, title, album, durSec)
	if err != nil {
		return LookupResult{}, err
	}
	if !found {
		res, err = c.fetchSearch(ctx, artist, title, album, durSec)
		if err != nil {
			return LookupResult{}, err
		}
	}

	ttl := lrclibHitTTL
	if res.Status == domain.LyricStatusNotFound {
		ttl = lrclibNotFoundTTL
	}
	now = nowFn()
	c.mu.Lock()
	if len(c.cache) >= lrclibMaxCacheEntries {
		for k, v := range c.cache {
			if !now.Before(v.expiresAt) {
				delete(c.cache, k)
			}
		}
		for len(c.cache) >= lrclibMaxCacheEntries {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range c.cache {
				if oldestKey == "" || v.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.expiresAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(c.cache, oldestKey)
		}
	}
	c.cache[cacheKey] = cachedLyricEntry{result: res, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
	return res, nil
}

func (c *Client) fetchGet(ctx context.Context, artist, title, album string, durSec int) (LookupResult, bool, error) {
	q := url.Values{}
	q.Set("artist_name", artist)
	q.Set("track_name", title)
	if album != "" {
		q.Set("album_name", album)
	}
	if durSec > 0 {
		q.Set("duration", strconv.Itoa(durSec))
	}

	var tr lrclibTrack
	found, err := c.getJSON(ctx, "/get", c.baseURL+"/get?"+q.Encode(), &tr)
	if err != nil {
		return LookupResult{}, false, err
	}
	if !found {
		return LookupResult{Status: domain.LyricStatusNotFound}, false, nil
	}
	if !lrclibTrackMatches(tr, artist, title, durSec) {
		return LookupResult{Status: domain.LyricStatusNotFound}, false, nil
	}
	res := classifyLRCLIBTrack(tr)
	if res.Status == domain.LyricStatusNotFound {
		return res, false, nil
	}
	return res, true, nil
}

func (c *Client) fetchSearch(ctx context.Context, artist, title, album string, durSec int) (LookupResult, error) {
	q := url.Values{}
	q.Set("artist_name", artist)
	q.Set("track_name", title)
	if album != "" {
		q.Set("album_name", album)
	}

	var candidates []lrclibTrack
	found, err := c.getJSON(ctx, "/search", c.baseURL+"/search?"+q.Encode(), &candidates)
	if err != nil {
		return LookupResult{}, err
	}
	if !found {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}

	var bestPlain *LookupResult
	var bestInstrumental *LookupResult
	for _, cand := range candidates {
		if !lrclibTrackMatches(cand, artist, title, durSec) {
			continue
		}
		res := classifyLRCLIBTrack(cand)
		switch res.Status {
		case domain.LyricStatusSynced:
			return res, nil
		case domain.LyricStatusPlain:
			if bestPlain == nil {
				cp := res
				bestPlain = &cp
			}
		case domain.LyricStatusInstrumental:
			if bestInstrumental == nil {
				cp := res
				bestInstrumental = &cp
			}
		}
	}
	if bestPlain != nil {
		return *bestPlain, nil
	}
	if bestInstrumental != nil {
		return *bestInstrumental, nil
	}
	return LookupResult{Status: domain.LyricStatusNotFound}, nil
}

func lrclibTrackMatches(cand lrclibTrack, artist, title string, durSec int) bool {
	if durSec > 0 && cand.Duration > 0 && math.Abs(cand.Duration-float64(durSec)) > searchDurationTolSec {
		return false
	}
	if cand.TrackName != "" && !matcher.MatchEquivalent(cand.TrackName, title) {
		return false
	}
	if cand.ArtistName != "" && !matcher.MatchEquivalent(cand.ArtistName, artist) {
		return false
	}
	return true
}

func (c *Client) getJSON(ctx context.Context, op, endpoint string, dst any) (bool, error) {
	nowFn := c.now
	if nowFn == nil {
		nowFn = time.Now
	}
	c.mu.Lock()
	blockedUntil := c.cacheCooldownUntilLocked()
	c.mu.Unlock()
	if wait := blockedUntil.Sub(nowFn()); wait > 0 {
		return false, fmt.Errorf("lrclib in cooldown for %s", wait.Round(time.Second))
	}
	if err := c.limiter.Wait(ctx); err != nil {
		return false, fmt.Errorf("lrclib rate limit: %w", err)
	}
	err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		URL: endpoint,
		Headers: map[string]string{
			"User-Agent": c.userAgent,
			"Accept":     "application/json",
		},
		MaxBytes: 2 << 20,
		Budget:   c.budget,
		Provider: "lrclib",
		Spacing:  250 * time.Millisecond,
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
		return false, &statusError{op: op, err: se}
	}
	return false, fmt.Errorf("lrclib %s: %w", op, err)
}

type statusError struct {
	op  string
	err *httpclient.HTTPStatusError
}

func (e *statusError) Error() string {
	return fmt.Sprintf("lrclib %s returned HTTP %d: %s", e.op, e.err.StatusCode, strings.TrimSpace(string(e.err.Body)))
}

func (e *statusError) Unwrap() error {
	return e.err
}

func (c *Client) cacheCooldownUntilLocked() time.Time {
	return c.blockedUntil
}

func (c *Client) recordCooldown(now time.Time, se *httpclient.HTTPStatusError) {
	if se == nil {
		return
	}
	var wait time.Duration
	switch {
	case se.IsForbidden():
		wait = 15 * time.Minute
	case se.IsRateLimited() || se.StatusCode == http.StatusServiceUnavailable:
		if ra, ok := se.RetryAfter(); ok && ra > 0 {
			wait = ra
		} else {
			wait = 30 * time.Second
		}
	default:
		return
	}
	until := now.Add(wait)
	c.mu.Lock()
	if until.After(c.blockedUntil) {
		c.blockedUntil = until
	}
	c.mu.Unlock()
}

func classifyLRCLIBTrack(tr lrclibTrack) LookupResult {
	if tr.Instrumental {
		return LookupResult{
			Status:       domain.LyricStatusInstrumental,
			Instrumental: true,
		}
	}
	if synced := strings.TrimSpace(tr.SyncedLyrics); synced != "" {
		return LookupResult{
			Status:       domain.LyricStatusSynced,
			SyncedLyrics: synced,
			PlainLyrics:  strings.TrimSpace(tr.PlainLyrics),
		}
	}
	if plain := strings.TrimSpace(tr.PlainLyrics); plain != "" {
		return LookupResult{
			Status:      domain.LyricStatusPlain,
			PlainLyrics: plain,
		}
	}
	return LookupResult{Status: domain.LyricStatusNotFound}
}
