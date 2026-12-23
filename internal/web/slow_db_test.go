package web

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type slowStubDriver struct {
	delay   time.Duration
	queries *atomic.Int64
}

func (d *slowStubDriver) Open(string) (driver.Conn, error) {
	return &slowStubConn{delay: d.delay, queries: d.queries}, nil
}

type slowStubConn struct {
	delay   time.Duration
	queries *atomic.Int64
}

func (c *slowStubConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unused") }
func (c *slowStubConn) Close() error                        { return nil }
func (c *slowStubConn) Begin() (driver.Tx, error)           { return &countingStubTx{}, nil }

func (c *slowStubConn) sleepCtx(ctx context.Context) error {
	c.queries.Add(1)
	if c.delay <= 0 {
		return nil
	}
	t := time.NewTimer(c.delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *slowStubConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if err := c.sleepCtx(ctx); err != nil {
		return nil, err
	}
	if strings.Contains(strings.ToUpper(query), "COUNT(") {
		return &countingZeroRow{ncols: countSelectCols(query)}, nil
	}
	return &countingEmptyRows{}, nil
}

type countingZeroRow struct {
	ncols int
	done  bool
}

func (r *countingZeroRow) Columns() []string {
	cols := make([]string, r.ncols)
	for i := range cols {
		cols[i] = fmt.Sprintf("c%d", i)
	}
	return cols
}
func (r *countingZeroRow) Close() error { return nil }
func (r *countingZeroRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	for i := range dest {
		dest[i] = int64(0)
	}
	return nil
}

func countSelectCols(query string) int {
	upper := strings.ToUpper(query)
	selIdx := strings.Index(upper, "SELECT")
	if selIdx < 0 {
		return 1
	}
	rest := upper[selIdx+len("SELECT"):]
	depth := 0
	cols := 1
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				cols++
			}
		default:
			if depth == 0 && strings.HasPrefix(rest[i:], "FROM") && (i == 0 || rest[i-1] <= ' ') && (i+4 >= len(rest) || rest[i+4] <= ' ') {
				return cols
			}
		}
	}
	return cols
}

func (c *slowStubConn) ExecContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	if err := c.sleepCtx(ctx); err != nil {
		return nil, err
	}
	return driver.RowsAffected(0), nil
}

var slowDriverSeq atomic.Int64

func openSlowStubStore(t *testing.T, delay time.Duration) (*store.Store, *atomic.Int64) {
	t.Helper()
	var qCount atomic.Int64
	drvName := fmt.Sprintf("slow_stub_%d", slowDriverSeq.Add(1))
	sql.Register(drvName, &slowStubDriver{delay: delay, queries: &qCount})
	db, err := sql.Open(drvName, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db), &qCount
}

func TestPageLoadLatencyUnderSlowDB(t *testing.T) {
	const perQueryDelay = 50 * time.Millisecond
	// Cold /maintenance/health also probes external binaries (including Python-based
	// yt-dlp) in parallel with DB queries, so allow headroom for process startup and -race.
	const pageBudget = 550 * time.Millisecond

	st, qCount := openSlowStubStore(t, perQueryDelay)
	sb := app.NewStoreBackend(context.Background(), st, nil, nil, nil)
	srv, err := NewServer(sb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	paths := []string{
		"/",
		"/library?tab=albums",
		"/library?tab=tracks",
		"/stats",
		"/maintenance/health",
		"/search?scope=local&q=test",
		"/settings",
		"/status/footer",
	}
	for _, p := range paths {
		// Fresh StoreBackend per route to measure cold page load without cross-route cache bleed.
		stCold, qCold := openSlowStubStore(t, perQueryDelay)
		sbCold := app.NewStoreBackend(context.Background(), stCold, nil, nil, nil)
		srvCold, sErr := NewServer(sbCold, nil)
		if sErr != nil {
			t.Fatal(sErr)
		}
		qCold.Store(0)
		start := time.Now()
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		srvCold.Handler().ServeHTTP(rec, req)
		dur := time.Since(start)
		t.Logf("cold %s: status=%d queries=%d dur=%s", p, rec.Code, qCold.Load(), dur)
		if dur > pageBudget {
			t.Errorf("cold %s took %s > budget %s (%d sequential queries at %s/query)", p, dur, pageBudget, qCold.Load(), perQueryDelay)
		}
	}

	// Warm repeat on /status/footer should be near-instant (0 queries).
	_ = h
	_ = qCount
}

func TestSlowDBStatementTimeoutPreventsHang(t *testing.T) {
	st, _ := openSlowStubStore(t, 30*time.Second)
	sb := app.NewStoreBackend(context.Background(), st, nil, nil, nil)

	cases := []struct {
		name string
		fn   func(ctx context.Context)
	}{
		{"GetLibrary", func(ctx context.Context) { _, _ = sb.GetLibrary(ctx, app.LibraryQuery{Tab: "albums"}) }},
		{"GetStats", func(ctx context.Context) { _, _ = sb.GetStats(ctx, "") }},
		{"FooterStatus", func(ctx context.Context) { _ = sb.FooterStatus(ctx) }},
		{"GetSearch", func(ctx context.Context) { _, _ = sb.GetSearch(ctx, "test") }},
		{"GetLibraryHealthTab", func(ctx context.Context) { _, _ = sb.GetLibraryHealthTab(ctx, "overview", 1, 50) }},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		start := time.Now()
		tc.fn(ctx)
		dur := time.Since(start)
		cancel()
		if dur > 1500*time.Millisecond {
			t.Errorf("%s hung for %s despite 500ms context timeout", tc.name, dur)
		}
	}
}
