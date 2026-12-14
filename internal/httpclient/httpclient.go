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
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var slowLogThreshold = 3 * time.Second

// DefaultUserAgent identifies music-daemon on outbound metadata and cover art requests.
const DefaultUserAgent = "music-daemon/0.1.0 ( https://github.com/bnbvxcxz/music-daemon )"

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

// ProviderBudget persists upstream rate limits and Retry-After cooldowns across packages.
type ProviderBudget interface {
	Wait(ctx context.Context, provider string) error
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

// NewTransport returns a pooled HTTP transport suitable for reuse across requests.
func NewTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewClient returns a pooled HTTP client that attaches DefaultUserAgent when unset.
func NewClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &userAgentTransport{
			base: NewTransport(),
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

// IsBlockedIP reports whether ip is loopback, private, link-local, multicast, unspecified, CGNAT, or benchmarking.
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10 (CGNAT) and 198.18.0.0/15 (benchmarking).
		if (ip4[0] == 100 && ip4[1]&0xc0 == 64) || (ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19)) {
			return true
		}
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
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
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
	tr := NewTransport()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	return &http.Client{
		Timeout: timeout,
		Transport: &userAgentTransport{
			base: tr,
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
	return doBytes(ctx, client, cfg, false)
}

// DoJSON executes an outbound HTTP request, enforces 2xx status, closes resp.Body,
// and unmarshals a non-empty JSON response into dst. Non-2xx responses return *HTTPStatusError.
func DoJSON(ctx context.Context, client *http.Client, cfg JSONRequest, dst any) error {
	body, err := doBytes(ctx, client, cfg, true)
	if err != nil {
		return err
	}
	if dst != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, dst); err != nil {
			return fmt.Errorf("decode json: %w", err)
		}
	}
	return nil
}

func doBytes(ctx context.Context, client *http.Client, cfg JSONRequest, defaultAcceptJSON bool) ([]byte, error) {
	if cfg.Budget != nil && cfg.Provider != "" {
		if err := cfg.Budget.Wait(ctx, cfg.Provider); err != nil {
			return nil, err
		}
	}
	req, err := buildRequest(ctx, cfg, defaultAcceptJSON)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = NewClient(15 * time.Second)
	}
	target := RedactedURL(cfg.URL)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		dur := time.Since(start)
		if !errors.Is(err, context.Canceled) {
			log.Printf("WARN httpclient error method=%s url=%s dur=%s err=%v", req.Method, target, dur.Round(time.Millisecond), err)
		}
		return nil, fmt.Errorf("do request: %w", err)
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
		log.Printf("WARN httpclient read_error method=%s url=%s status=%d dur=%s err=%v", req.Method, target, resp.StatusCode, dur.Round(time.Millisecond), err)
		return nil, fmt.Errorf("read response: %w", err)
	}
	logRequestOutcome(req.Method, target, resp.StatusCode, retryAfter, dur)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Header:     resp.Header.Clone(),
			Body:       body,
		}
	}
	return body, nil
}

func logRequestOutcome(method, target string, status int, retryAfter string, dur time.Duration) {
	rounded := dur.Round(time.Millisecond)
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
