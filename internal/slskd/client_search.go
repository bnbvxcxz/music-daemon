package slskd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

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
	Interactive              bool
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

const defaultQueuedSearchTTL = 15 * time.Minute

// SearchAndPoll runs a Soulseek search, polls until completion or idle timeout,
// and deletes the search from slskd immediately after collecting responses.
func (c *Client) SearchAndPoll(ctx context.Context, searchText string, opts SearchOptions) (Search, error) {
	cacheKey := SearchCacheKey(searchText, opts)
	if !opts.BypassCache && c.searchCache != nil {
		if cached, ok := c.searchCache.Get(cacheKey); ok {
			return cached, nil
		}
	}
	if opts.BypassCache || cacheKey == "" {
		return c.executeSearchAndPoll(ctx, searchText, cacheKey, opts)
	}

	sfCtx, sfCancel := context.WithTimeout(context.WithoutCancel(ctx), defaultQueuedSearchTTL+c.searchTimeout+time.Minute)
	ch := c.searchFlight.DoChan(cacheKey, func() (any, error) {
		defer sfCancel()
		if c.searchCache != nil {
			if cached, ok := c.searchCache.Get(cacheKey); ok {
				return cached, nil
			}
		}
		return c.executeSearchAndPoll(sfCtx, searchText, cacheKey, opts)
	})

	select {
	case <-ctx.Done():
		return Search{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return Search{}, res.Err
		}
		return cloneSearch(res.Val.(Search)), nil
	}
}

func (c *Client) executeSearchAndPoll(ctx context.Context, searchText, cacheKey string, opts SearchOptions) (Search, error) {
	if c.searchCoord != nil {
		release, err := c.searchCoord.Acquire(ctx, opts.Interactive)
		if err != nil {
			return Search{}, err
		}
		defer release()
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

	return c.pollSearchUntilComplete(ctx, searchID, cacheKey, opts)
}

func (c *Client) pollSearchUntilComplete(ctx context.Context, searchID, cacheKey string, opts SearchOptions) (Search, error) {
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

	queuedDeadline := c.nowFn().Add(defaultQueuedSearchTTL)
	var deadline time.Time
	var lastActivity time.Time
	startedActive := false
	wasQueued := false
	lastCount := -1
	consecPollErrs := 0

	for {
		if sleepErr := sleepWithContext(ctx, pollInterval); sleepErr != nil {
			return Search{}, sleepErr
		}
		search, err := c.GetSearch(ctx, searchID, true)
		now := c.nowFn()
		if err != nil {
			if shouldAbortSearchPoll(ctx, err, consecPollErrs, startedActive, now, deadline, queuedDeadline) {
				return Search{}, err
			}
			consecPollErrs++
			continue
		}
		consecPollErrs = 0
		if len(search.Responses) == 0 && search.ResponseCount > 0 {
			if resps, rErr := c.GetSearchResponses(ctx, searchID); rErr == nil {
				search.Responses = resps
			}
		}

		if strings.Contains(strings.ToLower(search.State), "queued") {
			wasQueued = true
		} else if !startedActive {
			startedActive = true
			deadline = now.Add(totalTTL)
			lastActivity = now
		}

		if curCount := len(search.Responses); curCount != lastCount {
			lastCount = curCount
			if startedActive {
				lastActivity = now
			}
		}

		isDone := isSearchCompleted(search)
		if isDone || (startedActive && (now.After(deadline) || now.Sub(lastActivity) >= idleTTL)) || (!startedActive && now.After(queuedDeadline)) {
			domain.Debugf("slskd: search=%s done=%t state=%q wasQueued=%t responses=%d", searchID, isDone, search.State, wasQueued, len(search.Responses))
			if c.searchCache != nil && len(search.Responses) > 0 {
				c.searchCache.Set(cacheKey, search)
			}
			return search, nil
		}
	}
}

func shouldAbortSearchPoll(ctx context.Context, err error, consecPollErrs int, startedActive bool, now, deadline, queuedDeadline time.Time) bool {
	if ctx.Err() != nil || errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrRateLimited) || consecPollErrs >= 5 {
		return true
	}
	if startedActive {
		return !now.Before(deadline)
	}
	return !now.Before(queuedDeadline)
}

func isSearchCompleted(search Search) bool {
	return search.IsComplete || strings.TrimSpace(search.EndedAt) != "" || strings.Contains(strings.ToLower(search.State), "completed")
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
