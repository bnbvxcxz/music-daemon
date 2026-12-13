package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"
	"time"
)

type fnConnector struct{ d *fnDriver }

func (c *fnConnector) Connect(context.Context) (driver.Conn, error) { return &fnConn{d: c.d}, nil }
func (c *fnConnector) Driver() driver.Driver                        { return c.d }

func TestEntityCacheRepoAndUnmonitorArtistCancelsIncompleteTasks(t *testing.T) {
	var mu sync.Mutex
	var execQueries []string

	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			execQueries = append(execQueries, q)
			mu.Unlock()
			return driver.RowsAffected(2), nil
		},
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "UPDATE artists") && strings.Contains(q, "RETURNING monitored") {
				return &fnRows{cols: []string{"monitored"}, rows: [][]driver.Value{{false}}}, nil
			}
			if strings.Contains(q, "mb_entity_cache") {
				return &fnRows{
					cols: []string{"payload_json", "cached_at", "last_accessed_at", "hit_count"},
					rows: [][]driver.Value{{`{"name":"Perfume"}`, time.Now().UTC(), time.Now().UTC(), int64(3)}},
				}, nil
			}
			return &fnRows{}, nil
		},
	}

	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	cacheSt := New(sqlDB)
	ctx := context.Background()

	if err := cacheSt.EntityCache().Put(ctx, "artist", "11111111-1111-4111-8111-111111111111", `{"name":"Perfume"}`); err != nil {
		t.Fatalf("EntityCache Put error: %v", err)
	}
	entry, ok, err := cacheSt.EntityCache().Get(ctx, "artist", "11111111-1111-4111-8111-111111111111", 7*24*time.Hour)
	if err != nil || !ok || entry.HitCount != 3 || entry.Stale {
		t.Fatalf("EntityCache Get = (%+v, ok=%v, err=%v)", entry, ok, err)
	}
	if _, err := cacheSt.EntityCache().Prune(ctx, map[string]time.Duration{"artist": 7 * 24 * time.Hour}, 7*24*time.Hour); err != nil {
		t.Fatalf("EntityCache Prune error: %v", err)
	}

	monitored, err := cacheSt.Artists().ToggleArtistMonitoredAndCancel(ctx, "11111111-1111-4111-8111-111111111111")
	if err != nil || monitored {
		t.Fatalf("expected monitored=false, nil; got (%v, %v)", monitored, err)
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(execQueries, "\n---\n")
	if !strings.Contains(joined, "INSERT INTO mb_entity_cache") || !strings.Contains(joined, "DELETE FROM mb_entity_cache") {
		t.Fatalf("expected entity cache insert and prune queries, got:\n%s", joined)
	}
	if !strings.Contains(joined, "status IN ('pending', 'searching', 'downloading', 'staged')") {
		t.Fatalf("expected unmonitor to cancel incomplete wanted items, got:\n%s", joined)
	}
	if !strings.Contains(joined, "status IN ('pending', 'running')") {
		t.Fatalf("expected unmonitor to cancel pending/running jobs, got:\n%s", joined)
	}
}
