package mb

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const requestLogCapacity = 250

// RequestLogEntry captures one remote MusicBrainz HTTP request or local cache event.
type RequestLogEntry struct {
	Timestamp  time.Time
	Method     string
	Path       string
	StatusCode int
	Outcome    string // ok | 503 | 429 | 404 | error | cache_hit | stale_fallback
	DurationMS int64
	RetryAfter string
	Error      string
}

// RequestLogSummary aggregates counts over a slice of RequestLogEntry records.
type RequestLogSummary struct {
	Total          int
	OK             int
	Status503      int
	Status429      int
	Status404      int
	Errors         int
	CacheHits      int
	StaleFallbacks int
	CacheHitRate   int
}

type requestLogRing struct {
	mu      sync.RWMutex
	entries [requestLogCapacity]RequestLogEntry
	next    int
	count   int
}

var defaultRequestLog requestLogRing

// RecordRequestLog appends a sanitized MusicBrainz request or cache event to the in-memory ring buffer.
func RecordRequestLog(e RequestLogEntry) {
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if e.Method == "" {
		e.Method = http.MethodGet
	}
	e.Path = sanitizeLogPath(e.Path)
	e.Error = sanitizeLogError(e.Error)

	defaultRequestLog.mu.Lock()
	defaultRequestLog.entries[defaultRequestLog.next] = e
	defaultRequestLog.next = (defaultRequestLog.next + 1) % requestLogCapacity
	if defaultRequestLog.count < requestLogCapacity {
		defaultRequestLog.count++
	}
	defaultRequestLog.mu.Unlock()
}

// RecentRequestLogs returns up to limit entries newest-first.
func RecentRequestLogs(limit int) []RequestLogEntry {
	defaultRequestLog.mu.RLock()
	defer defaultRequestLog.mu.RUnlock()

	n := defaultRequestLog.count
	if limit > 0 && limit < n {
		n = limit
	}
	if n == 0 {
		return nil
	}
	out := make([]RequestLogEntry, 0, n)
	for i := 0; i < n; i++ {
		idx := (defaultRequestLog.next - 1 - i + requestLogCapacity) % requestLogCapacity
		out = append(out, defaultRequestLog.entries[idx])
	}
	return out
}

// ResetRequestLogs clears the in-memory ring buffer (primarily for tests).
func ResetRequestLogs() {
	defaultRequestLog.mu.Lock()
	defaultRequestLog.next = 0
	defaultRequestLog.count = 0
	defaultRequestLog.mu.Unlock()
}

// SummarizeRequestLogs calculates status/outcome counts and cache hit rate.
func SummarizeRequestLogs(entries []RequestLogEntry) RequestLogSummary {
	var s RequestLogSummary
	s.Total = len(entries)
	for _, e := range entries {
		switch e.Outcome {
		case "ok":
			s.OK++
		case "503":
			s.Status503++
		case "429":
			s.Status429++
		case "404":
			s.Status404++
		case "cache_hit":
			s.CacheHits++
		case "stale_fallback":
			s.StaleFallbacks++
		default:
			s.Errors++
		}
	}
	if s.Total > 0 {
		s.CacheHitRate = (s.CacheHits * 100) / s.Total
	}
	return s
}

func formatLogPath(path string, params url.Values) string {
	if len(params) == 0 {
		return sanitizeLogPath(path)
	}
	q := url.Values{}
	for k, vals := range params {
		if k == "fmt" {
			continue
		}
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	encoded := q.Encode()
	if encoded == "" {
		return sanitizeLogPath(path)
	}
	return sanitizeLogPath(path + "?" + encoded)
}

func sanitizeLogPath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) > 200 {
		return p[:200] + "…"
	}
	return p
}

func sanitizeLogError(msg string) string {
	msg = strings.TrimSpace(strings.ReplaceAll(msg, "\n", " "))
	if len(msg) > 160 {
		return msg[:160] + "…"
	}
	return msg
}

func classifyRequestOutcome(statusCode int, err error) string {
	if err == nil {
		return "ok"
	}
	switch statusCode {
	case http.StatusServiceUnavailable:
		return "503"
	case http.StatusTooManyRequests:
		return "429"
	case http.StatusNotFound:
		return "404"
	default:
		return "error"
	}
}
