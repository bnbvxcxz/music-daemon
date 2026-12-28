// Package httpclient provides pooled HTTP clients, SSRF-safe dialing, URL builders, and shared provider rate-limit budgets.
package httpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"
)

var slowLogThreshold = 3 * time.Second

// DefaultUserAgent identifies music-daemon on outbound metadata and cover art requests.
var DefaultUserAgent = "music-daemon/0.1.0 ( https://github.com/bnbvxcxz/music-daemon )"

// SetUserAgentVersion updates DefaultUserAgent to report the running build version.
func SetUserAgentVersion(version string) {
	v := strings.TrimSpace(version)
	if v == "" || v == "dev" {
		return
	}
	DefaultUserAgent = fmt.Sprintf("music-daemon/%s ( https://github.com/bnbvxcxz/music-daemon )", v)
}

type interactivePriorityKey struct{}

// WithInteractivePriority marks ctx as an interactive UI request so shared
// provider rate limiters prioritize it over background sweeps.
func WithInteractivePriority(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithValue(ctx, interactivePriorityKey{}, true)
}

// IsInteractivePriority reports whether ctx is marked as interactive UI priority.
func IsInteractivePriority(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(interactivePriorityKey{}).(bool)
	return v
}

// PriorityGate enforces strict interactive priority over background work.
// Background callers block while any interactive caller is active or waiting.
type PriorityGate struct {
	interactiveActive atomic.Int64
	mu                sync.Mutex
	notifyCh          chan struct{}
}

// EnterInteractive marks an interactive request as active and returns a release func.
func (g *PriorityGate) EnterInteractive() func() {
	if g == nil {
		return func() {}
	}
	g.interactiveActive.Add(1)
	return func() {
		if g.interactiveActive.Add(-1) == 0 {
			g.mu.Lock()
			if g.notifyCh != nil {
				close(g.notifyCh)
				g.notifyCh = nil
			}
			g.mu.Unlock()
		}
	}
}

// WaitBackground blocks until all interactive requests have drained or ctx is cancelled.
func (g *PriorityGate) WaitBackground(ctx context.Context) error {
	if g == nil {
		return nil
	}
	for g.interactiveActive.Load() > 0 {
		g.mu.Lock()
		if g.interactiveActive.Load() == 0 {
			g.mu.Unlock()
			return nil
		}
		if g.notifyCh == nil {
			g.notifyCh = make(chan struct{})
		}
		ch := g.notifyCh
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
	return nil
}

// JitterBackoff computes full-jitter exponential backoff honoring Retry-After.
func JitterBackoff(attempt int, base, maxDur, retryAfter time.Duration) time.Duration {
	if base <= 0 {
		base = 500 * time.Millisecond
	}
	if maxDur <= 0 {
		maxDur = 30 * time.Second
	}
	exp := base << min(max(attempt-1, 0), 6)
	if exp > maxDur {
		exp = maxDur
	}
	jittered := time.Duration(rand.Int64N(int64(exp) + 1))
	if retryAfter > jittered {
		return min(retryAfter, maxDur)
	}
	return max(jittered, base/2)
}

// CircuitStatus describes an open or half-open per-host circuit breaker.
type CircuitStatus struct {
	Host      string    `json:"host"`
	State     string    `json:"state"`
	Failures  int       `json:"failures"`
	OpenUntil time.Time `json:"open_until"`
}

// CircuitOpenError is returned when a host's circuit breaker is open.
type CircuitOpenError struct {
	Host  string
	Until time.Time
}

func (e *CircuitOpenError) Error() string {
	return fmt.Sprintf("circuit breaker open for %s until %s", e.Host, e.Until.Format(time.RFC3339))
}

type hostCircuit struct {
	failures      int
	state         string // "closed", "open", "half-open"
	openUntil     time.Time
	halfOpenUntil time.Time
	cooldown      time.Duration
}

type hostCircuitRegistry struct {
	mu    sync.Mutex
	hosts map[string]*hostCircuit
}

var defaultCircuits = &hostCircuitRegistry{
	hosts: make(map[string]*hostCircuit),
}

// OpenCircuits returns a snapshot of all currently open or half-open host circuits.
func OpenCircuits() []CircuitStatus {
	return defaultCircuits.snapshot(time.Now())
}

const halfOpenLeaseDuration = 30 * time.Second

func (r *hostCircuitRegistry) allow(host string, now time.Time) (bool, error) {
	if host == "" {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	hc, ok := r.hosts[host]
	if !ok || hc.state == "closed" {
		return false, nil
	}
	if hc.state == "open" {
		if now.Before(hc.openUntil) {
			return false, &CircuitOpenError{Host: host, Until: hc.openUntil}
		}
		hc.state = "half-open"
		hc.halfOpenUntil = now.Add(halfOpenLeaseDuration)
		return true, nil
	}
	// In half-open state, allow a single probe until halfOpenUntil expires.
	if now.Before(hc.halfOpenUntil) {
		return false, &CircuitOpenError{Host: host, Until: hc.halfOpenUntil}
	}
	hc.halfOpenUntil = now.Add(halfOpenLeaseDuration)
	return true, nil
}

func (r *hostCircuitRegistry) recordSuccess(host string) {
	if host == "" {
		return
	}
	r.mu.Lock()
	delete(r.hosts, host)
	r.mu.Unlock()
}

func (r *hostCircuitRegistry) recordFailure(host string, now time.Time) {
	if host == "" {
		return
	}
	const tripThreshold = 5
	const minCooldown = 60 * time.Second
	const maxCooldown = 5 * time.Minute

	r.mu.Lock()
	defer r.mu.Unlock()
	hc, ok := r.hosts[host]
	if !ok {
		hc = &hostCircuit{state: "closed", cooldown: minCooldown}
		r.hosts[host] = hc
	}
	hc.failures++
	if hc.state == "half-open" || hc.failures >= tripThreshold {
		if hc.state == "half-open" {
			hc.cooldown = min(hc.cooldown*2, maxCooldown)
		} else if hc.cooldown < minCooldown {
			hc.cooldown = minCooldown
		}
		hc.state = "open"
		hc.openUntil = now.Add(hc.cooldown)
		hc.halfOpenUntil = time.Time{}
	}
}

func (r *hostCircuitRegistry) snapshot(now time.Time) []CircuitStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []CircuitStatus
	for host, hc := range r.hosts {
		if hc.state == "closed" {
			continue
		}
		if hc.state == "open" && !now.Before(hc.openUntil) {
			continue
		}
		out = append(out, CircuitStatus{
			Host:      host,
			State:     hc.state,
			Failures:  hc.failures,
			OpenUntil: hc.openUntil,
		})
	}
	return out
}

// ProviderBudget persists upstream rate limits and Retry-After cooldowns across packages.
type ProviderBudget interface {
	Wait(ctx context.Context, provider string) error
	ReserveSlot(ctx context.Context, provider string, spacing time.Duration) (bool, time.Time, error)
	RecordResponse(ctx context.Context, provider string, status int, retryAfterHeader string, minSpacing time.Duration)
}

type userAgentTransport struct {
	base http.RoundTripper
	ua   string
}

func (t *userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") == "" {
		clone := req.Clone(req.Context())
		clone.Header.Set("User-Agent", t.ua)
		req = clone
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("round trip: %w", err)
	}
	return resp, nil
}

var (
	sharedDialer = &net.Dialer{
		Timeout:       5 * time.Second,
		KeepAlive:     30 * time.Second,
		FallbackDelay: 300 * time.Millisecond,
	}
	sharedBaseTransport = newBaseTransport(false)
	sharedSafeTransport = newBaseTransport(true)
	getFlight           singleflight.Group
)

func newBaseTransport(ssrfSafe bool) *http.Transport {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           sharedDialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if ssrfSafe {
		safeDialer := &net.Dialer{
			Timeout:       5 * time.Second,
			KeepAlive:     30 * time.Second,
			FallbackDelay: 300 * time.Millisecond,
			Control: func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					host = address
				}
				ip := net.ParseIP(host)
				if ip == nil || IsBlockedIP(ip) {
					return fmt.Errorf("ssrf blocked dial to %q", host)
				}
				return nil
			},
		}
		tr.Proxy = nil
		tr.DialContext = safeDialer.DialContext
	}
	return tr
}

// NewTransport returns a pooled HTTP transport suitable for reuse across requests.
func NewTransport() *http.Transport {
	return newBaseTransport(false)
}

// NewClient returns a pooled HTTP client sharing the base transport and attaching DefaultUserAgent when unset.
func NewClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &userAgentTransport{
			base: sharedBaseTransport,
			ua:   DefaultUserAgent,
		},
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			return nil
		},
	}
}

var nat64CIDR = func() *net.IPNet {
	_, n, _ := net.ParseCIDR("64:ff9b::/96")
	return n
}()

// IsBlockedIP reports whether ip is loopback, private, link-local, multicast, unspecified, CGNAT, benchmarking, or NAT64.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8 ("this" network), 100.64.0.0/10 (CGNAT), 198.18.0.0/15 (benchmarking), and 240.0.0.0/4 (reserved).
		if ip4[0] == 0 ||
			(ip4[0] == 100 && ip4[1]&0xc0 == 64) ||
			(ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19)) ||
			ip4[0]&0xf0 == 240 {
			return true
		}
	} else if nat64CIDR != nil && nat64CIDR.Contains(ip) {
		return true
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

// ValidateExternalURL verifies that rawURL is an http/https URL not targeting local/private hosts.
func ValidateExternalURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported url scheme %q", u.Scheme)
	}
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" {
		return nil, fmt.Errorf("missing url host")
	}
	if strings.Contains(host, "%") {
		return nil, fmt.Errorf("blocked ip zone in host %q", host)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return nil, fmt.Errorf("blocked local host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil && IsBlockedIP(ip) {
		return nil, fmt.Errorf("blocked ip address %q", host)
	}
	return u, nil
}

// NewSafeClient returns a pooled HTTP client that blocks SSRF to private/loopback IPs on dial and redirects.
func NewSafeClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &userAgentTransport{
			base: sharedSafeTransport,
			ua:   DefaultUserAgent,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if _, err := ValidateExternalURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

// BuildURL joins base and path elements using url.JoinPath.
func BuildURL(base string, elem ...string) (string, error) {
	u, err := url.JoinPath(strings.TrimSpace(base), elem...)
	if err != nil {
		return "", fmt.Errorf("join url path: %w", err)
	}
	return u, nil
}

// NormalizeBaseURL trims whitespace/trailing slashes and repairs missing "//" in
// http:host or https:host (or missing scheme) so http.Client always sees a Host.
func NormalizeBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "http://"), strings.HasPrefix(lower, "https://"):
		return s
	case strings.HasPrefix(lower, "http:"):
		rest := strings.TrimLeft(s[len("http:"):], "/")
		if rest == "" {
			return ""
		}
		return "http://" + rest
	case strings.HasPrefix(lower, "https:"):
		rest := strings.TrimLeft(s[len("https:"):], "/")
		if rest == "" {
			return ""
		}
		return "https://" + rest
	case strings.Contains(s, "://"):
		return s
	default:
		return "http://" + strings.TrimLeft(s, "/")
	}
}

// WithQuery appends or replaces query parameters on rawURL cleanly via url.Parse.
func WithQuery(rawURL string, q url.Values) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}
	merged := u.Query()
	for k, vals := range q {
		merged.Del(k)
		for _, v := range vals {
			merged.Add(k, v)
		}
	}
	u.RawQuery = merged.Encode()
	return u.String(), nil
}

// RedactedURL strips query strings, fragments, and userinfo so API keys and tokens are never logged.
func RedactedURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		base, _, _ := strings.Cut(strings.TrimSpace(rawURL), "?")
		base, _, _ = strings.Cut(base, "#")
		return base
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// ParseRetryAfter parses an HTTP Retry-After header (delta-seconds or HTTP-date).
func ParseRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if sec, err := strconv.Atoi(raw); err == nil {
		if sec <= 0 {
			return 0, true
		}
		return time.Duration(sec) * time.Second, true
	}
	if ts, err := http.ParseTime(raw); err == nil {
		if d := ts.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

// HTTPStatusError is returned when an outbound HTTP request receives a non-2xx status code.
type HTTPStatusError struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// Error implements error.
func (e *HTTPStatusError) Error() string {
	msg := strings.TrimSpace(string(e.Body))
	if msg == "" {
		return fmt.Sprintf("http %d", e.StatusCode)
	}
	lower := strings.ToLower(msg)
	ct := ""
	if e.Header != nil {
		ct = strings.ToLower(e.Header.Get("Content-Type"))
	}
	if strings.Contains(ct, "text/html") || strings.Contains(lower, "<!doctype html") || strings.Contains(lower, "<html") || strings.HasPrefix(lower, "<") {
		return fmt.Sprintf("http %d: (html error body omitted)", e.StatusCode)
	}
	if len(msg) > 256 {
		msg = msg[:256] + "..."
	}
	return fmt.Sprintf("http %d: %s", e.StatusCode, msg)
}

// IsForbidden reports whether the status code is 403 Forbidden.
func (e *HTTPStatusError) IsForbidden() bool {
	return e != nil && e.StatusCode == http.StatusForbidden
}

// IsRateLimited reports whether the status code is 429 Too Many Requests.
func (e *HTTPStatusError) IsRateLimited() bool {
	return e != nil && e.StatusCode == http.StatusTooManyRequests
}

// IsTransient reports whether the status code represents a retryable transient upstream condition.
func (e *HTTPStatusError) IsTransient() bool {
	if e == nil {
		return false
	}
	return e.StatusCode == http.StatusTooManyRequests ||
		e.StatusCode == http.StatusBadGateway ||
		e.StatusCode == http.StatusServiceUnavailable ||
		e.StatusCode == http.StatusGatewayTimeout
}

// RetryAfter parses the Retry-After response header if present.
func (e *HTTPStatusError) RetryAfter() (time.Duration, bool) {
	if e == nil || e.Header == nil {
		return 0, false
	}
	return ParseRetryAfter(e.Header.Get("Retry-After"), time.Now())
}

// JSONRequest configures an outbound HTTP request executed by DoBytes or DoJSON.
type JSONRequest struct {
	Method   string
	URL      string
	Body     any
	Headers  map[string]string
	MaxBytes int64
	Budget   ProviderBudget
	Provider string
	Spacing  time.Duration
}

// DoBytes executes an outbound HTTP request, enforces 2xx status, closes resp.Body,
// and returns the bounded response body. Non-2xx responses return *HTTPStatusError.
func DoBytes(ctx context.Context, client *http.Client, cfg JSONRequest) ([]byte, error) {
	body, _, err := doBytes(ctx, client, cfg, false)
	return body, err
}

// DoJSON executes an outbound HTTP request, enforces 2xx status, closes resp.Body,
// and unmarshals a non-empty JSON response into dst. Non-2xx responses return *HTTPStatusError.
func DoJSON(ctx context.Context, client *http.Client, cfg JSONRequest, dst any) error {
	body, statusCode, err := doBytes(ctx, client, cfg, true)
	if err != nil {
		return err
	}
	if dst != nil {
		if len(bytes.TrimSpace(body)) == 0 {
			if statusCode == http.StatusNoContent {
				return nil
			}
			return fmt.Errorf("decode json: empty response body (HTTP %d)", statusCode)
		}
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode json: %w", err)
		}
	}
	return nil
}

type doBytesResult struct {
	body       []byte
	statusCode int
}

func doBytes(ctx context.Context, client *http.Client, cfg JSONRequest, defaultAcceptJSON bool) ([]byte, int, error) {
	isGet := (strings.TrimSpace(cfg.Method) == "" || strings.EqualFold(cfg.Method, http.MethodGet)) && cfg.Body == nil && len(cfg.Headers) == 0
	if !isGet {
		return doBytesOnce(ctx, client, cfg, defaultAcceptJSON)
	}
	sfKey := fmt.Sprintf("%s|%t|%t|%d|%s", cfg.Provider, IsInteractivePriority(ctx), defaultAcceptJSON, cfg.MaxBytes, cfg.URL)
	ch := getFlight.DoChan(sfKey, func() (any, error) {
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
		defer cancel()
		b, code, err := doBytesOnce(sfCtx, client, cfg, defaultAcceptJSON)
		if err != nil {
			return nil, err
		}
		return doBytesResult{body: b, statusCode: code}, nil
	})
	select {
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, 0, res.Err
		}
		r, _ := res.Val.(doBytesResult)
		return r.body, r.statusCode, nil
	}
}

func waitForProviderSlot(ctx context.Context, budget ProviderBudget, provider string, spacing time.Duration) error {
	if budget == nil || provider == "" {
		return nil
	}
	if spacing <= 0 {
		return budget.Wait(ctx, provider)
	}
	const maxInlineWait = 15 * time.Second
	for {
		reserved, until, err := budget.ReserveSlot(ctx, provider, spacing)
		if err != nil {
			return err
		}
		if reserved {
			return nil
		}
		now := time.Now().UTC()
		if !until.After(now) {
			return nil
		}
		wait := until.Sub(now)
		if IsInteractivePriority(ctx) && wait > 5*time.Second {
			// Interactive searches bypass long background cooldowns while still honoring host spacing.
			if spacing > 0 {
				t := time.NewTimer(spacing)
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-t.C:
				}
			}
			return nil
		}
		if wait > maxInlineWait {
			return fmt.Errorf("provider %s in cooldown until %s", provider, until.Format(time.RFC3339))
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

func doBytesOnce(ctx context.Context, client *http.Client, cfg JSONRequest, defaultAcceptJSON bool) ([]byte, int, error) {
	if err := waitForProviderSlot(ctx, cfg.Budget, cfg.Provider, cfg.Spacing); err != nil {
		return nil, 0, err
	}
	req, err := buildRequest(ctx, cfg, defaultAcceptJSON)
	if err != nil {
		return nil, 0, err
	}
	host := strings.ToLower(req.URL.Host)
	isHalfOpen := false
	if !IsInteractivePriority(ctx) {
		var circErr error
		isHalfOpen, circErr = defaultCircuits.allow(host, time.Now())
		if circErr != nil {
			return nil, 0, circErr
		}
	}
	if client == nil {
		client = NewClient(15 * time.Second)
	}
	target := RedactedURL(cfg.URL)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		dur := time.Since(start)
		if isHalfOpen || !errors.Is(err, context.Canceled) {
			defaultCircuits.recordFailure(host, time.Now())
			log.Printf("WARN httpclient error method=%s url=%s dur=%s err=%v", req.Method, target, dur.Round(time.Millisecond), err)
		}
		return nil, 0, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	retryAfter := resp.Header.Get("Retry-After")
	if cfg.Budget != nil && cfg.Provider != "" {
		cfg.Budget.RecordResponse(ctx, cfg.Provider, resp.StatusCode, retryAfter, cfg.Spacing)
	}
	limit := cfg.MaxBytes
	if limit <= 0 {
		limit = 8 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	dur := time.Since(start)
	if err != nil {
		defaultCircuits.recordFailure(host, time.Now())
		log.Printf("WARN httpclient read_error method=%s url=%s status=%d dur=%s err=%v", req.Method, target, resp.StatusCode, dur.Round(time.Millisecond), err)
		return nil, resp.StatusCode, fmt.Errorf("read response: %w", err)
	}
	switch {
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		ra, hasRA := ParseRetryAfter(retryAfter, time.Now())
		if isHalfOpen || resp.StatusCode != http.StatusServiceUnavailable || !hasRA || ra <= 0 || ra > 5*time.Second {
			defaultCircuits.recordFailure(host, time.Now())
		}
	case resp.StatusCode == http.StatusForbidden:
		if isHalfOpen {
			defaultCircuits.recordFailure(host, time.Now())
		}
	default:
		defaultCircuits.recordSuccess(host)
	}
	logRequestOutcome(req.Method, host, target, resp.StatusCode, retryAfter, dur)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Header:     resp.Header.Clone(),
			Body:       body,
		}
	}
	return body, resp.StatusCode, nil
}

var (
	consec503Mu sync.Mutex
	consec503   = make(map[string]int)
)

const consec503WarnThreshold = 3

func recordHost503(host string, status int) int {
	consec503Mu.Lock()
	defer consec503Mu.Unlock()
	if status == http.StatusServiceUnavailable {
		consec503[host]++
		return consec503[host]
	}
	delete(consec503, host)
	return 0
}

func logRequestOutcome(method, host, target string, status int, retryAfter string, dur time.Duration) {
	rounded := dur.Round(time.Millisecond)
	consec := recordHost503(host, status)
	if status == http.StatusServiceUnavailable {
		level := "DEBUG"
		if consec >= consec503WarnThreshold {
			level = "WARN"
		}
		if ra := strings.TrimSpace(retryAfter); ra != "" {
			log.Printf("%s httpclient status=%d method=%s url=%s dur=%s consecutive=%d retry_after=%s", level, status, method, target, rounded, consec, ra)
			return
		}
		log.Printf("%s httpclient status=%d method=%s url=%s dur=%s consecutive=%d", level, status, method, target, rounded, consec)
		return
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		if ra := strings.TrimSpace(retryAfter); ra != "" {
			log.Printf("WARN httpclient status=%d method=%s url=%s dur=%s retry_after=%s", status, method, target, rounded, ra)
			return
		}
		log.Printf("WARN httpclient status=%d method=%s url=%s dur=%s", status, method, target, rounded)
		return
	}
	if dur >= slowLogThreshold {
		log.Printf("WARN httpclient slow method=%s url=%s status=%d dur=%s", method, target, status, rounded)
	}
}

func buildRequest(ctx context.Context, cfg JSONRequest, defaultAcceptJSON bool) (*http.Request, error) {
	method := strings.TrimSpace(cfg.Method)
	if method == "" {
		method = http.MethodGet
	}
	reader, isJSONBody, err := prepareRequestBody(cfg.Body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.URL, reader)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	for k, v := range cfg.Headers {
		if k != "" {
			req.Header.Set(k, v)
		}
	}
	if isJSONBody && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if defaultAcceptJSON && req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", DefaultUserAgent)
	}
	return req, nil
}

func prepareRequestBody(body any) (io.Reader, bool, error) {
	if body == nil {
		return nil, false, nil
	}
	switch v := body.(type) {
	case io.Reader:
		return v, false, nil
	case []byte:
		return bytes.NewReader(v), false, nil
	case string:
		return strings.NewReader(v), false, nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, false, fmt.Errorf("marshal request: %w", err)
		}
		return bytes.NewReader(raw), true, nil
	}
}
