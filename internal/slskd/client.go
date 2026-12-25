// Package slskd implements a rate-limited REST client for slskd search,
// peer blacklisting, transfer tracking, and download path translation.
package slskd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"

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

// Sentinel errors returned by the slskd client.
var (
	// ErrSoulseekLoggedOut holds the ErrSoulseekLoggedOut value.
	ErrSoulseekLoggedOut  = errors.New("slskd is not logged in to Soulseek")
	ErrSoulseekConnecting = errors.New("slskd is connecting to Soulseek")
	ErrSoulseekBanned     = errors.New("slskd is banned or disconnected from Soulseek")
	ErrTransferStalled    = errors.New("slskd transfer stalled without progress")
	ErrTransferFailed     = errors.New("slskd transfer failed")
	ErrPeerRejected       = errors.New("slskd peer rejected or cancelled transfer")
	ErrUnauthorized       = errors.New("slskd unauthorized")
	ErrRateLimited        = errors.New("slskd rate limited")
	ErrTransientOutage    = errors.New("slskd transient outage")
)

// APIError represents APIError data.
type APIError struct {
	StatusCode int
	Endpoint   string
	Body       string
	RetryAfter time.Duration
	Err        error
}

func (e *APIError) Error() string {
	return fmt.Sprintf("slskd %s returned HTTP %d: %s", e.Endpoint, e.StatusCode, e.Body)
}

func (e *APIError) Unwrap() error {
	return e.Err
}

// SearchOptions represents SearchOptions data.
type SearchOptions struct {
	ID                       string
	SearchTimeoutMS          int
	IdleTimeoutMS            int
	PollInterval             time.Duration
	FileLimit                int
	FilterResponses          bool
	MaximumPeerQueueLength   int
	MinimumPeerUploadSpeed   int
	MinimumResponseFileCount int
	ResponseLimit            int
	BypassCache              bool
}

// SearchFile represents SearchFile data.
type SearchFile struct {
	Filename   string `json:"filename"`
	Size       int64  `json:"size"`
	BitRate    int    `json:"bitRate"`
	BitDepth   int    `json:"bitDepth"`
	SampleRate int    `json:"sampleRate"`
	Length     int    `json:"length"`
	Extension  string `json:"extension"`
	IsLocked   bool   `json:"isLocked"`
}

// SearchResponse represents SearchResponse data.
type SearchResponse struct {
	Username          string       `json:"username"`
	HasFreeUploadSlot bool         `json:"hasFreeUploadSlot"`
	UploadSpeed       int          `json:"uploadSpeed"`
	QueueLength       int          `json:"queueLength"`
	Files             []SearchFile `json:"files"`
	LockedFiles       []SearchFile `json:"lockedFiles"`
}

// Search represents Search data.
type Search struct {
	ID            string           `json:"id"`
	State         string           `json:"state"`
	IsComplete    bool             `json:"isComplete"`
	EndedAt       string           `json:"endedAt"`
	FileCount     int              `json:"fileCount"`
	ResponseCount int              `json:"responseCount"`
	Responses     []SearchResponse `json:"responses"`
}

// EnqueueFile represents EnqueueFile data.
type EnqueueFile struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

// Transfer represents Transfer data.
type Transfer struct {
	ID               string `json:"id"`
	Username         string `json:"username"`
	Filename         string `json:"filename"`
	State            string `json:"state"`
	Exception        string `json:"exception"`
	BytesTransferred int64  `json:"bytesTransferred"`
	Size             int64  `json:"size"`
	PlaceInQueue     int    `json:"placeInQueue"`
}

// EnqueueFailure represents EnqueueFailure data.
type EnqueueFailure struct {
	Filename string `json:"filename"`
	Message  string `json:"message"`
}

// EnqueueResult represents EnqueueResult data.
type EnqueueResult struct {
	Username   string
	TransferID string
	Transfers  []Transfer
	Failed     []EnqueueFailure
}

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

func isExplicitBanText(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, tok := range []string{"banned", "kicked", "flood"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// IsSoulseekBanText reports whether s indicates a Soulseek ban, kick, flood limit, or forced disconnect.
func IsSoulseekBanText(s string) bool {
	if isExplicitBanText(s) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, tok := range []string{"logged out", "loggedout", "not logged in", "not connected", "disconnected"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// IsBanOrLogoutError reports whether err reflects a Soulseek ban, logout, or forced server disconnect.
func IsBanOrLogoutError(err error) bool {
	return errors.Is(err, ErrSoulseekBanned) || errors.Is(err, ErrSoulseekLoggedOut)
}

// IsConnectingError reports whether err reflects a transient Soulseek connecting or login state.
func IsConnectingError(err error) bool {
	return errors.Is(err, ErrSoulseekConnecting)
}

func isConnectingBody(body string) bool {
	if isExplicitBanText(body) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(body))
	return strings.Contains(low, "currently: connecting") ||
		strings.Contains(low, "currently: loggingin") ||
		strings.Contains(low, "currently: logging in") ||
		strings.Contains(low, "is currently connecting") ||
		strings.Contains(low, "is currently logging in")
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
	c.poller = newDownloadPoller()
	return c
}

// InvalidateSearchCache removes a cached search entry for query.
func (c *Client) InvalidateSearchCache(query string) {
	if c != nil && c.searchCache != nil {
		c.searchCache.Invalidate(query)
	}
}

// ClearSearchCache clears all cached search responses.
func (c *Client) ClearSearchCache() {
	if c != nil && c.searchCache != nil {
		c.searchCache.Clear()
	}
}

func (c *Client) nowFn() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Client) pauseSearches(d time.Duration, err error) {
	if d <= 0 || err == nil {
		return
	}
	until := c.nowFn().Add(d)
	c.searchMu.Lock()
	if until.After(c.searchBlockedUntil) {
		c.searchBlockedUntil = until
		c.searchBlockErr = err
	}
	c.searchMu.Unlock()
}

func (c *Client) clearSearchPauseIfConnected() {
	c.searchMu.Lock()
	if errors.Is(c.searchBlockErr, ErrSoulseekLoggedOut) && !errors.Is(c.searchBlockErr, ErrSoulseekBanned) {
		c.searchBlockedUntil = time.Time{}
		c.searchBlockErr = nil
	}
	c.searchMu.Unlock()
}

func (c *Client) checkSearchPause() error {
	now := c.nowFn()
	c.searchMu.Lock()
	defer c.searchMu.Unlock()
	if now.Before(c.searchBlockedUntil) && c.searchBlockErr != nil {
		return c.searchBlockErr
	}
	return nil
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

// CreateSearch implements CreateSearch.
func (c *Client) CreateSearch(ctx context.Context, searchText string, opts SearchOptions) (string, error) {
	if err := c.checkSearchPause(); err != nil {
		return "", err
	}
	if c.searchLimiter != nil {
		if err := c.searchLimiter.Wait(ctx); err != nil {
			return "", fmt.Errorf("slskd search rate limit: %w", err)
		}
	}
	id := strings.TrimSpace(opts.ID)
	fileLimit := opts.FileLimit
	if fileLimit <= 0 {
		fileLimit = 1000
	}
	maxQueue := opts.MaximumPeerQueueLength
	if maxQueue <= 0 {
		maxQueue = 150
	}
	minSpeed := opts.MinimumPeerUploadSpeed
	if minSpeed <= 0 {
		minSpeed = 51200
	}
	minFiles := opts.MinimumResponseFileCount
	if minFiles <= 0 {
		minFiles = 1
	}
	respLimit := opts.ResponseLimit
	if respLimit <= 0 {
		respLimit = 150
	}
	searchTimeoutMS := opts.SearchTimeoutMS
	if searchTimeoutMS <= 0 {
		searchTimeoutMS = int(c.searchTimeout.Milliseconds())
	}

	reqBody := map[string]any{
		"searchText":               strings.TrimSpace(searchText),
		"fileLimit":                fileLimit,
		"filterResponses":          opts.FilterResponses,
		"maximumPeerQueueLength":   maxQueue,
		"minimumPeerUploadSpeed":   minSpeed,
		"minimumResponseFileCount": minFiles,
		"responseLimit":            respLimit,
		"searchTimeout":            searchTimeoutMS,
	}
	if id != "" {
		reqBody["id"] = id
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v0/searches", reqBody, &out); err != nil {
		domain.Debugf("slskd: search query=%q err=%v", strings.TrimSpace(searchText), err)
		return "", c.classifyCreateSearchError(err)
	}
	resID := strings.TrimSpace(out.ID)
	if resID == "" {
		resID = id
	}
	domain.Debugf("slskd: started search id=%s query=%q", resID, strings.TrimSpace(searchText))
	return resID, nil
}

func (c *Client) armSearchBanCooldown(apiErr *APIError) error {
	banErr := fmt.Errorf("%w: http %d %s", ErrSoulseekBanned, apiErr.StatusCode, apiErr.Body)
	cooldown := defaultSearchBanCooldown
	if apiErr.RetryAfter > cooldown {
		cooldown = apiErr.RetryAfter
	}
	c.pauseSearches(cooldown, banErr)
	log.Printf("ERROR slskd search rejected (cooling down %s): %v", cooldown, banErr)
	return banErr
}

func (c *Client) classifyCreateSearchError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if isExplicitBanText(apiErr.Body) || apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode == http.StatusForbidden {
		return c.armSearchBanCooldown(apiErr)
	}
	if apiErr.StatusCode == http.StatusConflict && isConnectingBody(apiErr.Body) {
		connErr := fmt.Errorf("%w: %s", ErrSoulseekConnecting, apiErr.Body)
		domain.Debugf("slskd: search deferred while Soulseek connecting: %s", strings.TrimSpace(apiErr.Body))
		return connErr
	}
	if IsSoulseekBanText(apiErr.Body) {
		return c.armSearchBanCooldown(apiErr)
	}
	if apiErr.StatusCode == http.StatusConflict {
		loggedOutErr := fmt.Errorf("%w: %s", ErrSoulseekLoggedOut, apiErr.Body)
		c.pauseSearches(defaultSearchBanCooldown, loggedOutErr)
		log.Printf("ERROR slskd Soulseek logged out / disconnected (cooling down %s): %v", defaultSearchBanCooldown, loggedOutErr)
		return loggedOutErr
	}
	return err
}

// GetSearch implements GetSearch.
func (c *Client) GetSearch(ctx context.Context, searchID string, includeResponses bool) (Search, error) {
	endpoint := fmt.Sprintf("/api/v0/searches/%s?includeResponses=%t", url.PathEscape(searchID), includeResponses)
	var out Search
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &out); err != nil {
		return Search{}, err
	}
	return out, nil
}

// GetSearchResponses implements GetSearchResponses.
func (c *Client) GetSearchResponses(ctx context.Context, searchID string) ([]SearchResponse, error) {
	endpoint := fmt.Sprintf("/api/v0/searches/%s/responses", url.PathEscape(searchID))
	var out []SearchResponse
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, &out); err != nil {
		domain.Debugf("slskd: search=%s responses err=%v", searchID, err)
		return nil, err
	}
	if len(out) > 0 {
		domain.Debugf("slskd: search=%s responses=%d", searchID, len(out))
	}
	return out, nil
}

// DeleteSearch implements DeleteSearch.
func (c *Client) DeleteSearch(ctx context.Context, searchID string) error {
	id := strings.TrimSpace(searchID)
	if id == "" {
		return nil
	}
	endpoint := fmt.Sprintf("/api/v0/searches/%s", url.PathEscape(id))
	err := c.doJSON(ctx, http.MethodPut, endpoint, nil, nil)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil
		}
	}
	err = c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil
		}
		return err
	}
	return nil
}

// SearchAndPoll runs a Soulseek search, polls until completion or idle timeout,
// and deletes the search from slskd immediately after collecting responses.
func (c *Client) SearchAndPoll(ctx context.Context, searchText string, opts SearchOptions) (Search, error) {
	if !opts.BypassCache && c.searchCache != nil {
		if cached, ok := c.searchCache.Get(searchText); ok {
			return cached, nil
		}
	}
	searchID, err := c.CreateSearch(ctx, searchText, opts)
	if err != nil {
		return Search{}, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.DeleteSearch(cleanupCtx, searchID)
	}()

	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = c.pollInterval
	}
	totalTTL := c.searchTimeout
	if opts.SearchTimeoutMS > 0 {
		totalTTL = time.Duration(opts.SearchTimeoutMS) * time.Millisecond
	}
	idleTTL := c.idleTimeout
	if opts.IdleTimeoutMS > 0 {
		idleTTL = time.Duration(opts.IdleTimeoutMS) * time.Millisecond
	}

	deadline := time.Now().Add(totalTTL)
	lastActivity := time.Now()
	lastCount := -1

	for {
		search, err := c.GetSearch(ctx, searchID, true)
		if err != nil {
			return Search{}, err
		}
		if len(search.Responses) == 0 && search.ResponseCount > 0 {
			if resps, rErr := c.GetSearchResponses(ctx, searchID); rErr == nil {
				search.Responses = resps
			}
		}

		curCount := len(search.Responses)
		if curCount != lastCount {
			lastCount = curCount
			lastActivity = time.Now()
		}

		if search.IsComplete || strings.TrimSpace(search.EndedAt) != "" || strings.Contains(strings.ToLower(search.State), "completed") {
			domain.Debugf("slskd: search=%s completed state=%q responses=%d", searchID, search.State, len(search.Responses))
			if c.searchCache != nil && len(search.Responses) > 0 {
				c.searchCache.Set(searchText, search)
			}
			return search, nil
		}
		if time.Now().After(deadline) || time.Since(lastActivity) >= idleTTL {
			domain.Debugf("slskd: search=%s idle/timeout state=%q responses=%d", searchID, search.State, len(search.Responses))
			if c.searchCache != nil && len(search.Responses) > 0 {
				c.searchCache.Set(searchText, search)
			}
			return search, nil
		}

		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Search{}, ctx.Err()
		case <-timer.C:
		}
	}
}

// EnqueueBatch implements EnqueueBatch.
func (c *Client) EnqueueBatch(ctx context.Context, username string, files []EnqueueFile) (EnqueueResult, error) {
	user := strings.TrimSpace(username)
	if user == "" || len(files) == 0 {
		return EnqueueResult{}, fmt.Errorf("username and at least one file are required")
	}
	if c.IsPeerOnCooldown(user) {
		return EnqueueResult{}, fmt.Errorf("%w: peer %s in stall cooldown", ErrTransferStalled, user)
	}

	endpoint := fmt.Sprintf("/api/v0/transfers/downloads/%s", url.PathEscape(user))
	var raw struct {
		Enqueued []Transfer       `json:"enqueued"`
		Failed   []EnqueueFailure `json:"failed"`
	}
	if err := c.doJSON(ctx, http.MethodPost, endpoint, files, &raw); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "must be connected and logged in") {
			return EnqueueResult{}, fmt.Errorf("%w: %w", ErrSoulseekLoggedOut, err)
		}
		return EnqueueResult{}, err
	}
	domain.Debugf("slskd: enqueue user=%s files=%d enqueued=%d failed=%d", user, len(files), len(raw.Enqueued), len(raw.Failed))
	if len(raw.Enqueued) == 0 && len(raw.Failed) > 0 {
		return EnqueueResult{}, fmt.Errorf("slskd enqueue failed: %s", raw.Failed[0].Message)
	}
	res := EnqueueResult{
		Username:  user,
		Transfers: raw.Enqueued,
		Failed:    raw.Failed,
	}
	if len(raw.Enqueued) > 0 {
		res.TransferID = raw.Enqueued[0].ID
	}
	return res, nil
}

// ListDownloads implements ListDownloads.
func (c *Client) ListDownloads(ctx context.Context) ([]Transfer, error) {
	var dirs []struct {
		Username    string `json:"username"`
		Directories []struct {
			Files []Transfer `json:"files"`
		} `json:"directories"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v0/transfers/downloads", nil, &dirs); err != nil {
		return nil, err
	}
	var out []Transfer
	for _, user := range dirs {
		for _, dir := range user.Directories {
			for _, f := range dir.Files {
				if strings.TrimSpace(f.Username) == "" {
					f.Username = user.Username
				}
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// DeleteTransfer implements DeleteTransfer.
func (c *Client) DeleteTransfer(ctx context.Context, username, transferID string, remove bool) error {
	user := strings.TrimSpace(username)
	id := strings.TrimSpace(transferID)
	if user == "" || id == "" {
		return nil
	}
	endpoint := fmt.Sprintf("/api/v0/transfers/downloads/%s/%s", url.PathEscape(user), url.PathEscape(id))
	if remove {
		endpoint += "?remove=true"
	}
	err := c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil
		}
	}
	return err
}

// WaitForTransfers polls slskd until all N enqueued transfers reach "Completed, Succeeded",
// returning ErrTransferFailed on terminal failure or ErrTransferStalled if no bytes advance.
func (c *Client) WaitForTransfers(ctx context.Context, username string, transferIDs []string) ([]Transfer, error) {
	if len(transferIDs) == 0 {
		return nil, nil
	}
	wanted := make(map[string]bool, len(transferIDs))
	for _, id := range transferIDs {
		wanted[id] = true
	}

	lastBytes := make(map[string]int64, len(transferIDs))
	lastProgress := time.Now()
	if c.poller == nil {
		c.poller = newDownloadPoller()
	}
	c.poller.addWaiter(ctx, c)
	defer c.poller.removeWaiter()

	var lastSeq uint64
	for {
		seq, all, ok, err := c.poller.waitForTick(ctx, lastSeq)
		if !ok {
			return nil, err
		}
		lastSeq = seq
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if time.Since(lastProgress) >= c.stallTimeout {
				return nil, fmt.Errorf("%w (slskd unreachable: %w)", ErrTransferStalled, err)
			}
			domain.Debugf("slskd: transient ListDownloads error during transfer poll (retrying): %v", err)
			continue
		}

		matched, succeeded, evalErr := evalTransferSnapshot(username, wanted, all, lastBytes, &lastProgress)
		if evalErr != nil {
			return matched, evalErr
		}
		if succeeded == len(transferIDs) && len(matched) == len(transferIDs) {
			domain.Debugf("slskd: transfers complete user=%s count=%d", username, len(matched))
			return matched, nil
		}
		if time.Since(lastProgress) >= c.stallTimeout {
			c.markPeerStalled(username)
			return matched, fmt.Errorf("%w after %s for peer %s", ErrTransferStalled, c.stallTimeout, username)
		}
	}
}

func evalTransferSnapshot(username string, wanted map[string]bool, all []Transfer, lastBytes map[string]int64, lastProgress *time.Time) ([]Transfer, int, error) {
	matched := make([]Transfer, 0, len(wanted))
	succeeded := 0
	for _, tr := range all {
		if !wanted[tr.ID] {
			continue
		}
		if username != "" && !strings.EqualFold(tr.Username, username) {
			continue
		}
		matched = append(matched, tr)
		if prev, ok := lastBytes[tr.ID]; !ok || tr.BytesTransferred > prev {
			lastBytes[tr.ID] = tr.BytesTransferred
			*lastProgress = time.Now()
		}
		if IsPeerRejection(tr.State, tr.Exception) {
			return matched, succeeded, fmt.Errorf("%w: %s (%s)", ErrPeerRejected, tr.Filename, tr.State)
		}
		if IsTransferFailed(tr.State) {
			return matched, succeeded, fmt.Errorf("%w: %s (%s)", ErrTransferFailed, tr.Filename, tr.State)
		}
		if IsTransferSucceeded(tr.State) {
			succeeded++
		}
	}
	return matched, succeeded, nil
}

// IsTransferSucceeded performs IsTransferSucceeded.
func IsTransferSucceeded(state string) bool {
	lower := strings.ToLower(state)
	return strings.Contains(lower, "completed") && strings.Contains(lower, "succeeded")
}

// IsTransferFailed performs IsTransferFailed.
func IsTransferFailed(state string) bool {
	lower := strings.ToLower(state)
	for _, bad := range []string{"cancelled", "timedout", "errored", "rejected", "aborted"} {
		if strings.Contains(lower, bad) {
			return true
		}
	}
	return false
}

// TranslateDownloadPath maps a Soulseek remote path or slskd container path
// into the local host filesystem path under localDownloadRoot.
func TranslateDownloadPath(slskdDownloadRoot, localDownloadRoot, remotePath string) (string, error) {
	cleanLocal := filepath.Clean(strings.TrimSpace(localDownloadRoot))
	if cleanLocal == "" || cleanLocal == "." {
		return "", fmt.Errorf("local download root is required")
	}

	normRemote := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	if normRemote == "" {
		return "", fmt.Errorf("remote path is empty")
	}

	// Strip Soulseek share prefix (e.g. "@@peername/...") if present.
	if strings.HasPrefix(normRemote, "@@") {
		if idx := strings.IndexByte(normRemote, '/'); idx >= 0 {
			normRemote = normRemote[idx+1:]
		}
	}

	normSlskdRoot := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(slskdDownloadRoot), "\\", "/"), "/")
	rel := normRemote
	if normSlskdRoot != "" && strings.HasPrefix(normRemote, normSlskdRoot+"/") {
		rel = strings.TrimPrefix(normRemote, normSlskdRoot+"/")
	} else {
		rel = strings.TrimLeft(rel, "/")
	}

	parts := strings.Split(path.Clean("/"+rel), "/")
	var safe []string
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		safe = append(safe, p)
	}
	if len(safe) == 0 {
		return "", fmt.Errorf("remote path %q resolved to empty relative path", remotePath)
	}

	fullSubpath := filepath.Clean(filepath.Join(append([]string{cleanLocal}, safe...)...))
	if found := probeExistingDownloadPath(cleanLocal, safe, fullSubpath); found != "" {
		domain.Debugf("slskd: TranslatePath matched %q -> %q", remotePath, found)
		return found, nil
	}

	domain.Debugf("slskd: TranslatePath no disk match for %q; fallback %q", remotePath, fullSubpath)
	return fullSubpath, nil
}

type downloadWalkCacheEntry struct {
	builtAt time.Time
	index   map[[2]string]string
}

var downloadWalkCache struct {
	mu    sync.Mutex
	roots map[string]downloadWalkCacheEntry
}

func lookupCachedDownloadPath(cleanLocal, leaf, file string) string {
	const cacheTTL = 60 * time.Second
	key := [2]string{leaf, file}
	now := time.Now()

	downloadWalkCache.mu.Lock()
	entry, ok := downloadWalkCache.roots[cleanLocal]
	if ok && now.Sub(entry.builtAt) < cacheTTL {
		p := entry.index[key]
		downloadWalkCache.mu.Unlock()
		if p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
		return ""
	}
	downloadWalkCache.mu.Unlock()

	idx := make(map[[2]string]string)
	_ = filepath.WalkDir(cleanLocal, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fs.SkipDir
		}
		if d == nil || d.IsDir() {
			return nil
		}
		k := [2]string{filepath.Base(filepath.Dir(p)), d.Name()}
		if _, exists := idx[k]; !exists {
			idx[k] = filepath.Clean(p)
		}
		return nil
	})

	downloadWalkCache.mu.Lock()
	if downloadWalkCache.roots == nil {
		downloadWalkCache.roots = make(map[string]downloadWalkCacheEntry)
	}
	if len(downloadWalkCache.roots) > 16 {
		downloadWalkCache.roots = make(map[string]downloadWalkCacheEntry)
	}
	downloadWalkCache.roots[cleanLocal] = downloadWalkCacheEntry{builtAt: now, index: idx}
	downloadWalkCache.mu.Unlock()

	return idx[key]
}

func probeExistingDownloadPath(cleanLocal string, safe []string, fullSubpath string) string {
	var probes []string
	if len(safe) >= 2 {
		probes = append(probes, filepath.Clean(filepath.Join(cleanLocal, safe[len(safe)-2], safe[len(safe)-1])))
	}
	probes = append(probes, fullSubpath)
	if len(safe) >= 1 {
		probes = append(probes, filepath.Clean(filepath.Join(cleanLocal, safe[len(safe)-1])))
	}

	seen := make(map[string]bool, len(probes))
	for _, cand := range probes {
		if seen[cand] {
			continue
		}
		seen[cand] = true
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}

	if len(safe) < 2 {
		return ""
	}
	return lookupCachedDownloadPath(cleanLocal, safe[len(safe)-2], safe[len(safe)-1])
}

// TranslatePath implements TranslatePath.
func (c *Client) TranslatePath(remotePath string) (string, error) {
	return TranslateDownloadPath(c.downloadRoot, c.localDownloadRoot, remotePath)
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
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		ra, _ := se.RetryAfter()
		var sentinel error
		switch se.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			sentinel = ErrUnauthorized
		case http.StatusTooManyRequests:
			sentinel = ErrRateLimited
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			sentinel = ErrTransientOutage
		}
		return &APIError{
			StatusCode: se.StatusCode,
			Endpoint:   endpoint,
			Body:       strings.TrimSpace(string(se.Body)),
			RetryAfter: ra,
			Err:        sentinel,
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("slskd request canceled: %w", err)
	}
	if strings.Contains(err.Error(), "decode json:") {
		return fmt.Errorf("decode %s response: %w", endpoint, err)
	}
	return fmt.Errorf("%w: %w", ErrTransientOutage, err)
}

// IsPeerRejection reports whether a transfer state or exception reflects a
// per-peer/per-file block, chat-code wall, or cancellation (never a global search ban).
func IsPeerRejection(state, exception string) bool {
	combined := strings.ToLower(state + " " + exception)
	for _, marker := range []string{"rejected", "cancelled", "aborted", "useroffline", "queued", "denied", "chat"} {
		if marker == "queued" {
			continue
		}
		if strings.Contains(combined, marker) {
			return true
		}
	}
	return false
}

const (
	maxActivePerPeer  = 2
	peerStallCooldown = 5 * time.Minute
)

// IsPeerOnCooldown reports whether username is temporarily cooled down after a stalled transfer.
func (c *Client) IsPeerOnCooldown(username string) bool {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return false
	}
	now := c.nowTime()
	c.peerMu.Lock()
	defer c.peerMu.Unlock()
	if len(c.peerCooldown) > 256 {
		c.pruneExpiredPeerCooldownLocked(now)
	}
	until, ok := c.peerCooldown[key]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(c.peerCooldown, key)
		return false
	}
	return true
}

func (c *Client) markPeerStalled(username string) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return
	}
	now := c.nowTime()
	c.peerMu.Lock()
	if c.peerCooldown == nil {
		c.peerCooldown = make(map[string]time.Time)
	}
	if len(c.peerCooldown) > 256 {
		c.pruneExpiredPeerCooldownLocked(now)
	}
	c.peerCooldown[key] = now.Add(peerStallCooldown)
	c.peerMu.Unlock()
}

func (c *Client) pruneExpiredPeerCooldownLocked(now time.Time) {
	for k, until := range c.peerCooldown {
		if !now.Before(until) {
			delete(c.peerCooldown, k)
		}
	}
}

// AcquirePeer limits concurrent active transfers per peer (max 2) and rejects cooled-down peers.
func (c *Client) AcquirePeer(ctx context.Context, username string) (func(), error) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return func() {}, nil
	}
	for {
		if c.IsPeerOnCooldown(key) {
			return nil, fmt.Errorf("%w: peer %s in stall cooldown", ErrTransferStalled, username)
		}
		c.peerMu.Lock()
		if c.peerActive == nil {
			c.peerActive = make(map[string]int)
		}
		if c.peerActive[key] < maxActivePerPeer {
			c.peerActive[key]++
			c.peerMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					c.peerMu.Lock()
					if c.peerActive[key] > 1 {
						c.peerActive[key]--
					} else {
						delete(c.peerActive, key)
					}
					c.peerMu.Unlock()
				})
			}, nil
		}
		c.peerMu.Unlock()
		t := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// RotatePeers returns peers rotated by the client's round-robin cursor, placing cooled-down peers last.
func (c *Client) RotatePeers(peers []string) []string {
	if len(peers) <= 1 {
		return peers
	}
	c.peerMu.Lock()
	start := c.peerRRIdx % len(peers)
	c.peerRRIdx++
	c.peerMu.Unlock()

	var healthy, cooled []string
	for i := 0; i < len(peers); i++ {
		p := peers[(start+i)%len(peers)]
		if c.IsPeerOnCooldown(p) {
			cooled = append(cooled, p)
		} else {
			healthy = append(healthy, p)
		}
	}
	return append(healthy, cooled...)
}

func (c *Client) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
