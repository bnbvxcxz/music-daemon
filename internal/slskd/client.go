// Package slskd implements a rate-limited REST client for slskd search,
// peer blacklisting, transfer tracking, and download path translation.
package slskd

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"

	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"
)

const (
	defaultTimeout           = 15 * time.Second
	defaultPollInterval      = 500 * time.Millisecond
	defaultSearchTTL         = 45 * time.Second
	defaultIdleTTL           = 15 * time.Second
	defaultStallTTL          = 2 * time.Minute
	defaultSearchSpacing     = 4500 * time.Millisecond
	defaultSearchBanCooldown = 30 * time.Minute
)

// ApplicationStatus represents ApplicationStatus data.
type ApplicationStatus struct {
	ServerState         string
	IsConnected         bool
	IsLoggedIn          bool
	DownloadPath        string
	Version             string
	ShareAutoRescan     bool
	ShareCacheRetention int
	UploadSlots         int
	UploadSpeedLimit    int
	UploadThrottled     bool
}

// IsConnecting reports whether slskd is in a transient Soulseek connecting or login state.
func (s ApplicationStatus) IsConnecting() bool {
	if IsSoulseekBanText(s.ServerState) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(s.ServerState))
	return strings.Contains(low, "connecting") || strings.Contains(low, "loggingin") || strings.Contains(low, "logging in")
}

// IsDisconnectedOrBanned reports whether slskd is disconnected from Soulseek or in a banned server state.
func (s ApplicationStatus) IsDisconnectedOrBanned() bool {
	if s.IsConnecting() {
		return false
	}
	return !s.IsConnected || !s.IsLoggedIn || IsSoulseekBanText(s.ServerState)
}

// Share represents a configured slskd shared directory entry.
type Share struct {
	ID          string `json:"id"`
	Alias       string `json:"alias"`
	LocalPath   string `json:"localPath"`
	RemotePath  string `json:"remotePath"`
	Directories int    `json:"directories"`
	Files       int    `json:"files"`
}

// SharesSummary summarizes slskd's configured shared directories and files.
type SharesSummary struct {
	Shares     []Share
	ShareCount int
	TotalDirs  int
	TotalFiles int
}

// IsNotSharing reports whether slskd has no shared directories or files.
func (s SharesSummary) IsNotSharing() bool {
	return s.ShareCount == 0 || (s.TotalDirs == 0 && s.TotalFiles == 0)
}

// Client represents Client data.
type Client struct {
	baseURL            string
	apiKey             string
	httpClient         *http.Client
	limiter            *rate.Limiter
	searchLimiter      *rate.Limiter
	searchMu           sync.Mutex
	searchBlockedUntil time.Time
	searchBlockErr     error
	now                func() time.Time
	downloadRoot       string
	localDownloadRoot  string
	pollInterval       time.Duration
	searchTimeout      time.Duration
	idleTimeout        time.Duration
	stallTimeout       time.Duration
	peerMu             sync.Mutex
	peerActive         map[string]int
	peerCooldown       map[string]time.Time
	peerRRIdx          int
	searchCache        *SearchCache
	searchFlight       singleflight.Group
	searchCoord        *searchCoordinator
	poller             *downloadPoller
}

// Option represents Option data.
type Option func(*Client)

// WithAPIKey performs WithAPIKey.
func WithAPIKey(key string) Option {
	return func(c *Client) { c.apiKey = strings.TrimSpace(key) }
}

// WithHTTPClient performs WithHTTPClient.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithRateLimiter performs WithRateLimiter.
func WithRateLimiter(lim *rate.Limiter) Option {
	return func(c *Client) {
		if lim != nil {
			c.limiter = lim
		}
	}
}

// WithDownloadRoots performs WithDownloadRoots.
func WithDownloadRoots(slskdRoot, localRoot string) Option {
	return func(c *Client) {
		c.downloadRoot = strings.TrimSpace(slskdRoot)
		c.localDownloadRoot = strings.TrimSpace(localRoot)
	}
}

// WithPollInterval performs WithPollInterval.
func WithPollInterval(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.pollInterval = d
		}
	}
}

// WithSearchTimeouts performs WithSearchTimeouts.
func WithSearchTimeouts(total, idle time.Duration) Option {
	return func(c *Client) {
		if total > 0 {
			c.searchTimeout = total
		}
		if idle > 0 {
			c.idleTimeout = idle
		}
	}
}

// WithStallTimeout performs WithStallTimeout.
func WithStallTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.stallTimeout = d
		}
	}
}

// WithSearchSpacing overrides the minimum delay enforced between Soulseek search requests.
func WithSearchSpacing(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.searchLimiter = rate.NewLimiter(rate.Every(d), 1)
		}
	}
}

// WithSearchCache configures the bounded TTL search response cache.
func WithSearchCache(ttl time.Duration, maxEntries int) Option {
	return func(c *Client) {
		c.searchCache = NewSearchCache(ttl, maxEntries, c.now)
	}
}

// NewClient performs NewClient.
func NewClient(baseURL string, opts ...Option) *Client {
	c := &Client{
		baseURL:       httpclient.NormalizeBaseURL(baseURL),
		httpClient:    httpclient.NewClient(defaultTimeout),
		limiter:       rate.NewLimiter(rate.Every(250*time.Millisecond), 2),
		searchLimiter: rate.NewLimiter(rate.Every(defaultSearchSpacing), 1),
		now:           time.Now,
		pollInterval:  defaultPollInterval,
		searchTimeout: defaultSearchTTL,
		idleTimeout:   defaultIdleTTL,
		stallTimeout:  defaultStallTTL,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.searchCache == nil {
		c.searchCache = NewSearchCache(defaultSearchCacheTTL, defaultSearchCacheMaxEntries, c.now)
	}
	c.searchCoord = newSearchCoordinator()
	c.poller = newDownloadPoller()
	return c
}

func (c *Client) nowFn() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// GetApplicationStatus queries /api/v0/application for server state and version.
func (c *Client) GetApplicationStatus(ctx context.Context) (ApplicationStatus, error) {
	var app struct {
		Version json.RawMessage `json:"version"`
		Server  struct {
			State       string `json:"state"`
			IsConnected bool   `json:"isConnected"`
			IsLoggedIn  bool   `json:"isLoggedIn"`
		} `json:"server"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v0/application", nil, &app); err != nil {
		return ApplicationStatus{}, err
	}
	st := ApplicationStatus{
		ServerState: app.Server.State,
		IsConnected: app.Server.IsConnected,
		IsLoggedIn:  app.Server.IsLoggedIn,
		Version:     parseAppVersion(app.Version),
	}
	if st.IsDisconnectedOrBanned() {
		if IsSoulseekBanText(st.ServerState) {
			c.pauseSearches(defaultSearchBanCooldown, fmt.Errorf("%w: %s", ErrSoulseekBanned, strings.TrimSpace(st.ServerState)))
		} else {
			c.pauseSearches(defaultSearchBanCooldown, fmt.Errorf("%w: server disconnected (state=%q)", ErrSoulseekLoggedOut, strings.TrimSpace(st.ServerState)))
		}
	} else if st.IsConnected && st.IsLoggedIn {
		c.clearSearchPauseIfConnected()
	}
	return st, nil
}

// GetShares queries /api/v0/shares for configured Soulseek shares.
func (c *Client) GetShares(ctx context.Context) (SharesSummary, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, "/api/v0/shares", nil, &raw); err != nil {
		return SharesSummary{}, err
	}
	shares, err := decodeSharesPayload(raw)
	if err != nil {
		return SharesSummary{}, fmt.Errorf("decode /api/v0/shares response: %w", err)
	}
	summary := SharesSummary{
		Shares:     shares,
		ShareCount: len(shares),
	}
	for _, sh := range shares {
		summary.TotalDirs += sh.Directories
		summary.TotalFiles += sh.Files
	}
	return summary, nil
}

// RescanShares triggers a share rescan in slskd via PUT /api/v0/shares.
func (c *Client) RescanShares(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPut, "/api/v0/shares", nil, nil)
}

// TestConnection implements TestConnection.
func (c *Client) TestConnection(ctx context.Context) (ApplicationStatus, error) {
	status, err := c.GetApplicationStatus(ctx)
	if err != nil {
		return ApplicationStatus{}, err
	}

	var opts struct {
		Directories struct {
			Downloads string `json:"downloads"`
		} `json:"directories"`
		Shares struct {
			Cache struct {
				Retention *int `json:"retention"`
			} `json:"cache"`
		} `json:"shares"`
		Transfers struct {
			Upload struct {
				Slots      *int `json:"slots"`
				SpeedLimit *int `json:"speedLimit"`
			} `json:"upload"`
		} `json:"transfers"`
		Global struct {
			Upload struct {
				Slots      *int `json:"slots"`
				SpeedLimit *int `json:"speedLimit"`
			} `json:"upload"`
		} `json:"global"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v0/options", nil, &opts); err == nil {
		status.DownloadPath = strings.TrimSpace(opts.Directories.Downloads)
		if opts.Shares.Cache.Retention != nil && *opts.Shares.Cache.Retention > 0 {
			status.ShareAutoRescan = true
			status.ShareCacheRetention = *opts.Shares.Cache.Retention
		}
		// Live slskd nests upload limits under transfers.upload; fall back to global.upload.
		slots := opts.Transfers.Upload.Slots
		if slots == nil {
			slots = opts.Global.Upload.Slots
		}
		speed := opts.Transfers.Upload.SpeedLimit
		if speed == nil {
			speed = opts.Global.Upload.SpeedLimit
		}
		if slots != nil {
			status.UploadSlots = *slots
		}
		if speed != nil {
			status.UploadSpeedLimit = *speed
		}
		// Treat both positive limits below math.MaxInt32 (slskd's unlimited sentinel) as throttled.
		status.UploadThrottled = status.UploadSlots > 0 && status.UploadSlots < math.MaxInt32 &&
			status.UploadSpeedLimit > 0 && status.UploadSpeedLimit < math.MaxInt32
	}
	return status, nil
}

func parseAppVersion(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var asStr string
	if json.Unmarshal(raw, &asStr) == nil {
		return strings.TrimSpace(asStr)
	}
	var asObj struct {
		Current string `json:"current"`
		Full    string `json:"full"`
	}
	if json.Unmarshal(raw, &asObj) == nil {
		if v := strings.TrimSpace(asObj.Current); v != "" {
			return v
		}
		return strings.TrimSpace(asObj.Full)
	}
	return ""
}

func decodeSharesPayload(raw json.RawMessage) ([]Share, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	var list []Share
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var wrapped struct {
		Local []Share `json:"local"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, fmt.Errorf("unmarshal shares payload: %w", err)
	}
	if wrapped.Local == nil {
		return nil, fmt.Errorf("unexpected shares payload shape")
	}
	return wrapped.Local, nil
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body any, dst any) error {
	if c.baseURL == "" {
		return fmt.Errorf("slskd base URL is empty")
	}
	if c.limiter != nil {
		if err := c.limiter.Wait(ctx); err != nil {
			return fmt.Errorf("slskd rate limit: %w", err)
		}
	}

	var rawBody any
	hdrs := map[string]string{}
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		rawBody = raw
		hdrs["Content-Type"] = "application/json"
	}
	if c.apiKey != "" {
		hdrs["X-API-Key"] = c.apiKey
	}

	err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		Method:   method,
		URL:      c.baseURL + endpoint,
		Body:     rawBody,
		Headers:  hdrs,
		MaxBytes: 16 << 20,
	}, dst)
	if err == nil {
		return nil
	}
	return ClassifyHTTPError(ctx.Err(), endpoint, err)
}

func (c *Client) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
