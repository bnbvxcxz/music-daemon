package slskd

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	// DefaultLatestReleaseURL points to the upstream slskd GitHub releases endpoint.
	DefaultLatestReleaseURL = "https://api.github.com/repos/slskd/slskd/releases/latest"
	defaultReleaseCheckTTL  = 12 * time.Hour
	baseReleaseFailBackoff  = 5 * time.Minute
)

// ReleaseChecker caches periodic checks for the latest upstream slskd release tag.
type ReleaseChecker struct {
	mu                  sync.Mutex
	fetchMu             sync.Mutex
	client              *http.Client
	releaseURL          string
	ttl                 time.Duration
	now                 func() time.Time
	lastCheck           time.Time
	lastFailureAt       time.Time
	consecutiveFailures int
	cachedTag           string
}

// NewReleaseChecker constructs a ReleaseChecker using an SSRF-safe HTTP client and 12h TTL.
func NewReleaseChecker() *ReleaseChecker {
	return NewReleaseCheckerWithClient(
		httpclient.NewSafeClient(10*time.Second),
		DefaultLatestReleaseURL,
		defaultReleaseCheckTTL,
		time.Now,
	)
}

// NewReleaseCheckerWithClient constructs a ReleaseChecker with custom HTTP client, URL, TTL, and clock.
func NewReleaseCheckerWithClient(client *http.Client, releaseURL string, ttl time.Duration, now func() time.Time) *ReleaseChecker {
	if client == nil {
		client = httpclient.NewSafeClient(10 * time.Second)
	}
	if strings.TrimSpace(releaseURL) == "" {
		releaseURL = DefaultLatestReleaseURL
	}
	if ttl <= 0 {
		ttl = defaultReleaseCheckTTL
	}
	if now == nil {
		now = time.Now
	}
	return &ReleaseChecker{
		client:     client,
		releaseURL: strings.TrimSpace(releaseURL),
		ttl:        ttl,
		now:        now,
	}
}

func (r *ReleaseChecker) isFreshLocked(now time.Time) bool {
	if !r.lastCheck.IsZero() && now.Sub(r.lastCheck) < r.ttl {
		return true
	}
	if r.consecutiveFailures > 0 && !r.lastFailureAt.IsZero() {
		backoff := baseReleaseFailBackoff << min(r.consecutiveFailures-1, 7)
		if backoff > r.ttl {
			backoff = r.ttl
		}
		if now.Sub(r.lastFailureAt) < backoff {
			return true
		}
	}
	return false
}

// LatestRelease returns the cached or freshly fetched latest slskd release tag,
// failing silently with exponential backoff when offline, timed out, or rate-limited.
func (r *ReleaseChecker) LatestRelease(ctx context.Context) (string, bool) {
	if r == nil {
		return "", false
	}
	now := r.now()
	r.mu.Lock()
	if r.isFreshLocked(now) {
		tag := r.cachedTag
		r.mu.Unlock()
		return tag, tag != ""
	}
	r.mu.Unlock()

	r.fetchMu.Lock()
	defer r.fetchMu.Unlock()

	now = r.now()
	r.mu.Lock()
	if r.isFreshLocked(now) {
		tag := r.cachedTag
		r.mu.Unlock()
		return tag, tag != ""
	}
	r.mu.Unlock()

	tag := r.fetchLatestTag(ctx)
	if ctx.Err() != nil {
		r.mu.Lock()
		prev := r.cachedTag
		r.mu.Unlock()
		return prev, prev != ""
	}
	now = r.now()

	r.mu.Lock()
	if tag != "" {
		r.cachedTag = tag
		r.lastCheck = now
		r.consecutiveFailures = 0
		r.lastFailureAt = time.Time{}
	} else {
		r.consecutiveFailures++
		r.lastFailureAt = now
		tag = r.cachedTag
	}
	r.mu.Unlock()
	return tag, tag != ""
}

func (r *ReleaseChecker) fetchLatestTag(ctx context.Context) string {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := httpclient.DoJSON(reqCtx, r.client, httpclient.JSONRequest{
		URL: r.releaseURL,
		Headers: map[string]string{
			"User-Agent": httpclient.DefaultUserAgent,
			"Accept":     "application/vnd.github+json",
		},
		MaxBytes: 1 << 20,
	}, &payload); err != nil {
		return ""
	}
	return strings.TrimSpace(payload.TagName)
}

// IsNewerVersion reports whether latest represents a strictly newer version than current.
func IsNewerVersion(current, latest string) bool {
	cur, okCur := parseSemver(current)
	lat, okLat := parseSemver(latest)
	if !okCur || !okLat {
		return false
	}
	return compareSemver(cur, lat) < 0
}

type parsedSemver struct {
	parts []int
	pre   string
}

func parseSemver(raw string) (parsedSemver, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return parsedSemver{}, false
	}
	core, pre, _ := strings.Cut(s, "-")
	fields := strings.Split(core, ".")
	parts := make([]int, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n < 0 {
			return parsedSemver{}, false
		}
		parts = append(parts, n)
	}
	if len(parts) == 0 {
		return parsedSemver{}, false
	}
	for len(parts) > 1 && parts[len(parts)-1] == 0 {
		parts = parts[:len(parts)-1]
	}
	return parsedSemver{parts: parts, pre: strings.ToLower(strings.TrimSpace(pre))}, true
}

func compareSemver(a, b parsedSemver) int {
	maxLen := len(a.parts)
	if len(b.parts) > maxLen {
		maxLen = len(b.parts)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(a.parts) {
			va = a.parts[i]
		}
		if i < len(b.parts) {
			vb = b.parts[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	case a.pre < b.pre:
		return -1
	default:
		return 1
	}
}
