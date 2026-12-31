package mb

import (
	"net/http"
	"testing"
	"time"
)

func TestRequestLogRingAndSummary(t *testing.T) {
	ResetRequestLogs()
	t.Cleanup(ResetRequestLogs)

	RecordRequestLog(RequestLogEntry{Timestamp: time.Now().UTC(), Method: http.MethodGet, Path: "/ws/2/artist/abc", StatusCode: 200, Outcome: "ok", DurationMS: 120})
	RecordRequestLog(RequestLogEntry{Timestamp: time.Now().UTC(), Method: http.MethodGet, Path: "/ws/2/release/def", StatusCode: 503, Outcome: "503", DurationMS: 45, RetryAfter: "30s", Error: "Service Unavailable"})
	RecordRequestLog(RequestLogEntry{Timestamp: time.Now().UTC(), Method: "CACHE", Path: "release/def", Outcome: "cache_hit"})
	RecordRequestLog(RequestLogEntry{Timestamp: time.Now().UTC(), Method: "CACHE", Path: "artist_rgs/abc", Outcome: "stale_fallback", Error: "upstream paused"})

	entries := RecentRequestLogs(10)
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries, got %d", len(entries))
	}
	if entries[0].Outcome != "stale_fallback" || entries[3].Outcome != "ok" {
		t.Fatalf("expected newest-first ordering, got first=%q last=%q", entries[0].Outcome, entries[3].Outcome)
	}
	sum := SummarizeRequestLogs(entries)
	if sum.Total != 4 || sum.OK != 1 || sum.Status503 != 1 || sum.CacheHits != 1 || sum.StaleFallbacks != 1 || sum.CacheHitRate != 25 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}
