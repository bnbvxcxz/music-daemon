package app

import (
	"context"
	"database/sql/driver"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetLibraryHealthReusesJobHealthCountOnJobsTab(t *testing.T) {
	var healthCountCalls atomic.Int32
	var failedOrStaleCalls atomic.Int32
	st := openAppStubStore(t, &appStubState{
		onQuery: func(q string) ([]string, [][]driver.Value) {
			switch {
			case strings.Contains(q, "FROM jobs") && strings.Contains(q, "FILTER"):
				// CountJobHealth returns (queued, failed, stale) or 3 cols
				if strings.Contains(q, "COUNT(*)") && strings.Count(q, "FILTER") >= 2 {
					healthCountCalls.Add(1)
					return []string{"queued", "failed", "stale"}, [][]driver.Value{{int64(1), int64(3), int64(2)}}
				}
				failedOrStaleCalls.Add(1)
				return []string{"count"}, [][]driver.Value{{int64(5)}}
			case strings.Contains(q, "FROM jobs"):
				return []string{"id", "kind", "payload_json", "status", "attempts", "max_attempts", "run_after", "last_error", "created_at", "updated_at"}, nil
			case strings.Contains(q, "FROM wanted_items"):
				return []string{"active", "failed", "imported"}, [][]driver.Value{{int64(0), int64(0), int64(0)}}
			default:
				return []string{"c"}, [][]driver.Value{{int64(0)}}
			}
		},
	})
	b := &StoreBackend{
		st: st,
		diag: diagnosticsCache{
			binDiag: ttlEntry[binDiagSnapshot]{
				val:      binDiagSnapshot{infos: []BinaryVersionInfo{{Name: "ffmpeg", Available: true}}},
				cachedAt: time.Now(),
				valid:    true,
			},
		},
	}
	hv, err := b.GetLibraryHealth(context.Background(), "jobs", 1, 50)
	if err != nil {
		t.Fatalf("GetLibraryHealth: %v", err)
	}
	if hv.JobsTotal != 5 {
		t.Fatalf("JobsTotal = %d, want 5 (3 failed + 2 stale)", hv.JobsTotal)
	}
	if healthCountCalls.Load() == 0 {
		t.Fatalf("expected CountJobHealth to be called")
	}
	if failedOrStaleCalls.Load() != 0 {
		t.Fatalf("expected redundant CountFailedOrStale not to be called, got %d", failedOrStaleCalls.Load())
	}
}
