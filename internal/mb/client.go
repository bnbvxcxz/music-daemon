package mb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"

	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

const (
	defaultBaseURL         = "https://musicbrainz.org/ws/2"
	defaultUserAgent       = "music-daemon/0.1.0 ( https://github.com/bnbvxcxz/music-daemon )"
	defaultTimeout         = 15 * time.Second
	defaultLimiterInterval = 1100 * time.Millisecond
	defaultBusyBackoff     = 2000 * time.Millisecond
	defaultOutagePause     = 30 * time.Second
	defaultOutageThreshold = 3
)

// ErrUpstreamPaused is returned when MusicBrainz fails repeatedly and the circuit breaker is open.
var ErrUpstreamPaused = errors.New("musicbrainz requests temporarily paused after upstream errors")

// APIError captures a non-2xx HTTP status returned by MusicBrainz.
type APIError struct {
	StatusCode int
	Endpoint   string
	Body       string
	RetryAfter time.Duration
	Cause      error
}

func (e *APIError) Error() string {
	switch e.StatusCode {
	case http.StatusServiceUnavailable:
		return "MusicBrainz is busy (HTTP 503)"
	case http.StatusTooManyRequests:
		return "MusicBrainz rate-limited (HTTP 429)"
	default:
		if e.Body != "" {
			return fmt.Sprintf("musicbrainz %s returned HTTP %d: %s", e.Endpoint, e.StatusCode, e.Body)
		}
		return fmt.Sprintf("musicbrainz %s returned HTTP %d", e.Endpoint, e.StatusCode)
	}
}

// Unwrap returns the underlying HTTP status error when present.
func (e *APIError) Unwrap() error {
	return e.Cause
}

// HumanError converts MusicBrainz upstream/rate-limit/outage errors into concise,
// user-facing messages without leaking raw JSON response bodies.
// Returns "" when err is nil or not a recognized MusicBrainz error.
func HumanError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrUpstreamPaused) {
		return "MusicBrainz is temporarily paused after upstream errors — try again shortly"
	}
	var status int
	var apiErr *APIError
	var se *httpclient.HTTPStatusError
	switch {
	case errors.As(err, &apiErr):
		status = apiErr.StatusCode
	case errors.As(err, &se):
		status = se.StatusCode
	default:
		return ""
	}
	switch status {
	case http.StatusServiceUnavailable:
		return "MusicBrainz is temporarily busy (HTTP 503) — try again shortly"
	case http.StatusTooManyRequests:
		return "MusicBrainz rate limit reached (HTTP 429) — try again shortly"
	default:
		if status >= 500 {
			return fmt.Sprintf("MusicBrainz is temporarily unavailable (HTTP %d) — try again shortly", status)
		}
		if status > 0 {
			return fmt.Sprintf("MusicBrainz returned HTTP %d", status)
		}
		return ""
	}
}

func formatStatusLogError(statusCode int, rawBody string) string {
	logErr := http.StatusText(statusCode)
	if rawBody == "" {
		return logErr
	}
	if len(rawBody) > 512 {
		rawBody = rawBody[:512] + "..."
	}
	return logErr + ": " + rawBody
}

// ProviderBudget persists upstream rate limits and Retry-After cooldowns.
type ProviderBudget = httpclient.ProviderBudget

// Client represents Client data.
type Client struct {
	baseURL         string
	userAgent       string
	httpClient      *http.Client
	limiter         *rate.Limiter
	busyBackoff     time.Duration
	outagePause     time.Duration
	outageThreshold int
	now             func() time.Time
	budget          ProviderBudget

	sf                  singleflight.Group
	sfMu                sync.Mutex
	sfWaiters           map[string]*sfWaiterGroup
	priorityGate        httpclient.PriorityGate
	lastInteractiveUnix atomic.Int64
	outageMu            sync.Mutex
	failures            int
	pausedUntil         time.Time

	artistNameCache           *Cache[string, string]
	tagArtistsCache           *Cache[string, domain.TagArtistSearchResult]
	trackRGCache              *Cache[string, string]
	trackRGNegCache           *Cache[string, struct{}]
	catalogSearchCache        *Cache[string, CatalogSearchResult]
	catalogSearchPartialCache *Cache[string, CatalogSearchResult]
	artistProfileCache        *Cache[string, ArtistProfile]
}

// Option configures a Client instance.
type Option func(*Client)

// WithBaseURL overrides the MusicBrainz API root (used by httptest fixtures).
func WithBaseURL(raw string) Option {
	return func(c *Client) {
		c.baseURL = strings.TrimRight(strings.TrimSpace(raw), "/")
	}
}

// WithUserAgent sets the required MusicBrainz User-Agent header.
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

// WithRateLimiter overrides the default <= 1 req/sec limiter (for fast offline tests).
func WithRateLimiter(lim *rate.Limiter) Option {
	return func(c *Client) {
		if lim != nil {
			c.limiter = lim
		}
	}
}

// WithBusyBackoff sets the pause duration after a 503 Service Unavailable response.
func WithBusyBackoff(d time.Duration) Option {
	return func(c *Client) {
		if d >= 0 {
			c.busyBackoff = d
		}
	}
}

// WithOutagePolicy configures the consecutive-failure threshold and pause window.
func WithOutagePolicy(threshold int, pause time.Duration) Option {
	return func(c *Client) {
		if threshold > 0 {
			c.outageThreshold = threshold
		}
		if pause >= 0 {
			c.outagePause = pause
		}
	}
}

// WithClock injects a clock used for cache TTLs and outage pause windows.
func WithClock(now func() time.Time) Option {
	return func(c *Client) {
		if now != nil {
			c.now = now
		}
	}
}

// WithProviderBudget attaches a persistent upstream rate-limit budget.
func WithProviderBudget(b ProviderBudget) Option {
	return func(c *Client) {
		c.budget = b
	}
}

type maxBusyRetriesKey struct{}

// WithMaxBusyRetries limits how many 503/429 retries a single MusicBrainz request may perform
// on ctx (e.g. interactive UI searches use 1 retry instead of blocking for 14+ seconds).
func WithMaxBusyRetries(ctx context.Context, maxRetries int) context.Context {
	if maxRetries < 0 {
		maxRetries = 0
	}
	return context.WithValue(ctx, maxBusyRetriesKey{}, maxRetries)
}

func maxBusyRetriesFromContext(ctx context.Context, def int) int {
	if ctx == nil {
		return def
	}
	if v, ok := ctx.Value(maxBusyRetriesKey{}).(int); ok {
		return v
	}
	return def
}

// NewClient constructs a MusicBrainz client enforcing <= 1 req/sec by default.
func NewClient(opts ...Option) *Client {
	c := &Client{
		baseURL:         defaultBaseURL,
		userAgent:       defaultUserAgent,
		httpClient:      httpclient.NewClient(defaultTimeout),
		limiter:         rate.NewLimiter(rate.Every(defaultLimiterInterval), 1),
		busyBackoff:     defaultBusyBackoff,
		outagePause:     defaultOutagePause,
		outageThreshold: defaultOutageThreshold,
		now:             time.Now,
	}
	for _, opt := range opts {
		opt(c)
	}

	c.artistNameCache = NewCache[string, string](time.Hour, 0, c.now)
	c.tagArtistsCache = NewCache[string, domain.TagArtistSearchResult](6*time.Hour, 200, c.now)
	c.trackRGCache = NewCache[string, string](6*time.Hour, 500, c.now)
	c.trackRGNegCache = NewCache[string, struct{}](10*time.Minute, 500, c.now)
	c.catalogSearchCache = NewCache[string, CatalogSearchResult](15*time.Minute, 128, c.now)
	c.catalogSearchPartialCache = NewCache[string, CatalogSearchResult](2*time.Minute, 64, c.now)
	c.artistProfileCache = NewCache[string, ArtistProfile](30*time.Minute, 128, c.now)
	return c
}

func (c *Client) getJSON(ctx context.Context, path string, params url.Values, dst any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !httpclient.IsInteractivePriority(ctx) {
		if err := c.checkOutage(); err != nil {
			return err
		}
	}

	maxRetries := maxBusyRetriesFromContext(ctx, 3)
	sfKey := fmt.Sprintf("%s?%s", path, params.Encode())
	for sfAttempt := 0; sfAttempt < 2; sfAttempt++ {
		done, err := c.runSingleflightGet(ctx, path, params, sfKey, maxRetries, dst, sfAttempt == 0)
		if done {
			return err
		}
	}
	return fmt.Errorf("musicbrainz request: canceled")
}

func (c *Client) doBytesWithRetry(sfCtx context.Context, path string, params url.Values, wg *sfWaiterGroup, maxRetries int, sfTimeout time.Duration) ([]byte, error) {
	body, reqErr := c.doBytes(sfCtx, path, params)
	for attempt := 1; attempt <= maxRetries && isRetryableStatus(reqErr); attempt++ {
		if wg.hasInteractive.Load() {
			// Interactive callers cap retries at 1 instead of blocking behind background retry loops.
			if attempt > 1 {
				break
			}
		} else if !httpclient.IsInteractivePriority(sfCtx) {
			if waitErr := c.priorityGate.WaitBackground(sfCtx); waitErr != nil {
				return nil, waitErr
			}
			if outErr := c.checkOutage(); outErr != nil {
				return nil, outErr
			}
		}
		backoff := c.computeBusyBackoff(sfCtx, attempt, reqErr, sfTimeout)
		if backoff < 0 {
			c.recordFailure(reqErr)
			return nil, reqErr
		}
		if sleepErr := sleepWithContext(sfCtx, backoff); sleepErr != nil {
			c.recordFailure(sleepErr)
			return nil, sleepErr
		}
		body, reqErr = c.doBytes(sfCtx, path, params)
	}
	if reqErr != nil {
		c.recordFailure(reqErr)
		return nil, reqErr
	}
	c.recordSuccess()
	return body, nil
}

func (c *Client) runSingleflightGet(ctx context.Context, path string, params url.Values, sfKey string, maxRetries int, dst any, allowCancelRetry bool) (bool, error) {
	wg := c.acquireSFWaiter(sfKey, httpclient.IsInteractivePriority(ctx))
	ch := c.sf.DoChan(sfKey, func() (any, error) {
		sfTimeout := defaultTimeout * 3
		if c.httpClient != nil && c.httpClient.Timeout > 0 {
			sfTimeout = c.httpClient.Timeout * 3
		}
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sfTimeout)
		c.setSFCancel(wg, cancel)
		defer func() {
			cancel()
			c.clearSFWaiter(sfKey, wg)
		}()
		return c.doBytesWithRetry(sfCtx, path, params, wg, maxRetries, sfTimeout)
	})
	select {
	case <-ctx.Done():
		c.releaseSFWaiter(wg)
		return true, ctx.Err()
	case res := <-ch:
		c.releaseSFWaiter(wg)
		if res.Err != nil {
			if allowCancelRetry && errors.Is(res.Err, context.Canceled) && ctx.Err() == nil {
				return false, nil
			}
			return true, fmt.Errorf("musicbrainz request: %w", res.Err)
		}
		body, _ := res.Val.([]byte)
		if err := json.Unmarshal(body, dst); err != nil {
			return true, fmt.Errorf("decode musicbrainz response %s: %w", path, err)
		}
		return true, nil
	}
}

type sfWaiterGroup struct {
	waiters        int
	cancel         context.CancelFunc
	hasInteractive atomic.Bool
}

func (c *Client) acquireSFWaiter(key string, interactive bool) *sfWaiterGroup {
	c.sfMu.Lock()
	defer c.sfMu.Unlock()
	if c.sfWaiters == nil {
		c.sfWaiters = make(map[string]*sfWaiterGroup)
	}
	wg, ok := c.sfWaiters[key]
	if !ok {
		wg = &sfWaiterGroup{}
		c.sfWaiters[key] = wg
	}
	wg.waiters++
	if interactive {
		wg.hasInteractive.Store(true)
	}
	return wg
}

func (c *Client) setSFCancel(wg *sfWaiterGroup, cancel context.CancelFunc) {
	c.sfMu.Lock()
	wg.cancel = cancel
	noWaiters := wg.waiters <= 0
	c.sfMu.Unlock()
	if noWaiters {
		cancel()
	}
}

func (c *Client) releaseSFWaiter(wg *sfWaiterGroup) {
	c.sfMu.Lock()
	wg.waiters--
	var cancel context.CancelFunc
	if wg.waiters <= 0 {
		cancel = wg.cancel
	}
	c.sfMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Client) clearSFWaiter(key string, wg *sfWaiterGroup) {
	c.sfMu.Lock()
	if c.sfWaiters[key] == wg {
		delete(c.sfWaiters, key)
	}
	c.sfMu.Unlock()
}

func isRetryableStatus(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusServiceUnavailable || apiErr.StatusCode == http.StatusTooManyRequests)
}

func (c *Client) computeBusyBackoff(_ context.Context, attempt int, reqErr error, sfTimeout time.Duration) time.Duration {
	var retryAfter time.Duration
	var apiErr *APIError
	if errors.As(reqErr, &apiErr) && apiErr.RetryAfter > 0 {
		retryAfter = apiErr.RetryAfter
	}
	base := c.busyBackoff
	if base <= 0 {
		base = 1500 * time.Millisecond
	}
	if retryAfter > sfTimeout {
		return -1
	}
	jittered := httpclient.JitterBackoff(attempt, base, sfTimeout, 0)
	if retryAfter > 0 {
		// Honor small Retry-After headers (e.g. 1s) while adding jittered exponential backoff
		// on retries so concurrent workers do not wake up in lockstep and trigger a 503 storm.
		return min(max(retryAfter, retryAfter/2+jittered), sfTimeout)
	}
	return min(jittered, sfTimeout)
}

func (c *Client) doBytes(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if httpclient.IsInteractivePriority(ctx) {
		release := c.priorityGate.EnterInteractive()
		defer func() {
			c.lastInteractiveUnix.Store(c.now().UnixNano())
			release()
		}()
	} else {
		const interactiveCooldown = 750 * time.Millisecond
		for {
			if err := c.priorityGate.WaitBackground(ctx); err != nil {
				return nil, err
			}
			lastNs := c.lastInteractiveUnix.Load()
			inCooldown := lastNs > 0 && c.now().Sub(time.Unix(0, lastNs)) < interactiveCooldown
			if !inCooldown {
				break
			}
			t := time.NewTimer(150 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
	}
	if c.budget == nil {
		if err := c.limiter.Wait(ctx); err != nil {
			return nil, fmt.Errorf("musicbrainz rate limiter: %w", err)
		}
	}

	q := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	q.Set("fmt", "json")

	endpoint := c.baseURL + path
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	started := time.Now()
	body, err := httpclient.DoBytes(ctx, c.httpClient, httpclient.JSONRequest{
		URL: endpoint,
		Headers: map[string]string{
			"User-Agent": c.userAgent,
			"Accept":     "application/json",
		},
		MaxBytes: 8 << 20,
		Budget:   c.budget,
		Provider: "musicbrainz",
		Spacing:  defaultLimiterInterval,
	})
	dur := time.Since(started)
	logPath := formatLogPath(path, params)
	if err != nil {
		domain.Debugf("musicbrainz: GET %s dur=%s err=%v", path, dur.Round(time.Millisecond), err)
		var se *httpclient.HTTPStatusError
		if errors.As(err, &se) {
			ra, _ := se.RetryAfter()
			raStr := ""
			if ra > 0 {
				raStr = ra.Round(time.Second).String()
			}
			rawBody := strings.TrimSpace(string(se.Body))
			apiErr := &APIError{
				StatusCode: se.StatusCode,
				Endpoint:   path,
				Body:       rawBody,
				RetryAfter: ra,
				Cause:      se,
			}
			RecordRequestLog(RequestLogEntry{
				Timestamp:  started.UTC(),
				Method:     http.MethodGet,
				Path:       logPath,
				StatusCode: se.StatusCode,
				Outcome:    classifyRequestOutcome(se.StatusCode, apiErr),
				DurationMS: dur.Milliseconds(),
				RetryAfter: raStr,
				Error:      formatStatusLogError(se.StatusCode, rawBody),
			})
			return nil, apiErr
		}
		RecordRequestLog(RequestLogEntry{
			Timestamp:  started.UTC(),
			Method:     http.MethodGet,
			Path:       logPath,
			StatusCode: 0,
			Outcome:    "error",
			DurationMS: dur.Milliseconds(),
			Error:      err.Error(),
		})
		return nil, fmt.Errorf("musicbrainz request %s: %w", path, err)
	}
	RecordRequestLog(RequestLogEntry{
		Timestamp:  started.UTC(),
		Method:     http.MethodGet,
		Path:       logPath,
		StatusCode: http.StatusOK,
		Outcome:    "ok",
		DurationMS: dur.Milliseconds(),
	})
	return body, nil
}

func (c *Client) checkOutage() error {
	c.outageMu.Lock()
	defer c.outageMu.Unlock()

	if c.pausedUntil.IsZero() {
		return nil
	}
	if c.now().Before(c.pausedUntil) {
		return ErrUpstreamPaused
	}
	c.pausedUntil = time.Time{}
	c.failures = 0
	return nil
}

func (c *Client) recordSuccess() {
	c.outageMu.Lock()
	c.failures = 0
	c.pausedUntil = time.Time{}
	c.outageMu.Unlock()
}

// OutageUntil returns the timestamp until which background MusicBrainz requests are paused, if any.
func (c *Client) OutageUntil() time.Time {
	if c == nil {
		return time.Time{}
	}
	c.outageMu.Lock()
	defer c.outageMu.Unlock()
	if !c.pausedUntil.IsZero() && c.now().Before(c.pausedUntil) {
		return c.pausedUntil
	}
	return time.Time{}
}

func doSingleflight[T any](ctx context.Context, sf *singleflight.Group, key string, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	if err := ctx.Err(); err != nil {
		var zero T
		return zero, err
	}
	if timeout <= 0 {
		timeout = defaultTimeout * 3
	}
	ch := sf.DoChan(key, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		return fn(sfCtx)
	})
	select {
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			var zero T
			return zero, res.Err
		}
		v, _ := res.Val.(T)
		return v, nil
	}
}

func (c *Client) recordFailure(err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	// 4xx responses (except 429 Too Many Requests) reflect client input, not an upstream outage.
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode >= 400 && apiErr.StatusCode < 500 && apiErr.StatusCode != http.StatusTooManyRequests {
		return
	}

	c.outageMu.Lock()
	defer c.outageMu.Unlock()
	c.failures++
	if c.failures >= c.outageThreshold && c.outagePause > 0 {
		c.pausedUntil = c.now().Add(c.outagePause)
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
