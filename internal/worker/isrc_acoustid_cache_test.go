package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type memEntityCacheConnector struct {
	mu   sync.Mutex
	rows map[string]string // "kind|mbid" -> payload_json
}

func (c *memEntityCacheConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *memEntityCacheConnector) Driver() driver.Driver                        { return nil }
func (c *memEntityCacheConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *memEntityCacheConnector) Close() error                                 { return nil }
func (c *memEntityCacheConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }

func (c *memEntityCacheConnector) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) >= 3 {
		k, _ := args[0].Value.(string)
		id, _ := args[1].Value.(string)
		payload, _ := args[2].Value.(string)
		c.mu.Lock()
		c.rows[k+"|"+id] = payload
		c.mu.Unlock()
	}
	return driver.RowsAffected(1), nil
}

func (c *memEntityCacheConnector) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) >= 2 {
		k, _ := args[0].Value.(string)
		id, _ := args[1].Value.(string)
		c.mu.Lock()
		payload, ok := c.rows[k+"|"+id]
		c.mu.Unlock()
		if ok {
			now := time.Now().UTC()
			return &memCacheRow{
				cols: []string{"payload_json", "cached_at", "last_accessed_at", "hit_count"},
				vals: []driver.Value{payload, now, now, int64(1)},
			}, nil
		}
	}
	return &memCacheRow{done: true}, nil
}

type memCacheRow struct {
	cols []string
	vals []driver.Value
	done bool
}

func (r *memCacheRow) Columns() []string { return r.cols }
func (r *memCacheRow) Close() error      { return nil }
func (r *memCacheRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	copy(dest, r.vals)
	r.done = true
	return nil
}

type countingISRCLookup struct {
	calls atomic.Int32
	hits  []mb.RecordingSearchHit
	err   error
}

func (c *countingISRCLookup) LookupISRC(context.Context, string) ([]mb.RecordingSearchHit, error) {
	c.calls.Add(1)
	return c.hits, c.err
}

func TestCachedLookupISRCReusesCacheForHitsAndNotFound(t *testing.T) {
	conn := &memEntityCacheConnector{rows: make(map[string]string)}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })
	w := NewWorker(Config{}, store.New(db), nil, nil, nil, nil, nil, nil, nil, nil, nil)

	lookup := &countingISRCLookup{
		hits: []mb.RecordingSearchHit{{MBID: "rec-1", Title: "Song"}},
	}
	got1, err := w.cachedLookupISRC(context.Background(), lookup, "USRC17607839", releaseGroupCacheTTL)
	if err != nil || len(got1) != 1 || got1[0].MBID != "rec-1" {
		t.Fatalf("first cachedLookupISRC = (%+v, %v)", got1, err)
	}
	got2, err := w.cachedLookupISRC(context.Background(), lookup, "USRC17607839", releaseGroupCacheTTL)
	if err != nil || len(got2) != 1 || got2[0].MBID != "rec-1" {
		t.Fatalf("second cachedLookupISRC = (%+v, %v)", got2, err)
	}
	if lookup.calls.Load() != 1 {
		t.Fatalf("expected 1 upstream ISRC lookup call, got %d", lookup.calls.Load())
	}

	missLookup := &countingISRCLookup{err: &mb.APIError{StatusCode: http.StatusNotFound, Body: "not found"}}
	if _, err := w.cachedLookupISRC(context.Background(), missLookup, "USRC99999999", releaseGroupCacheTTL); err != nil {
		t.Fatalf("first negative cachedLookupISRC err: %v", err)
	}
	if _, err := w.cachedLookupISRC(context.Background(), missLookup, "USRC99999999", releaseGroupCacheTTL); err != nil {
		t.Fatalf("second negative cachedLookupISRC err: %v", err)
	}
	if missLookup.calls.Load() != 1 {
		t.Fatalf("expected 1 upstream ISRC lookup call for negative cache, got %d", missLookup.calls.Load())
	}
}

func TestFindMatchViaAcoustIDDefersOnTransientError(t *testing.T) {
	dir := t.TempDir()
	fakeFP := filepath.Join(dir, "fpcalc")
	if err := os.WriteFile(fakeFP, []byte("#!/bin/sh\necho DURATION=180\necho FINGERPRINT=fp-test\n"), 0o755); err != nil {
		t.Fatalf("write fake fpcalc: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer srv.Close()

	ac := NewAcoustIDClient("test-key", fakeFP)
	ac.BaseURL = srv.URL
	ac.HTTPClient = srv.Client()
	ac.Spacing = time.Millisecond

	w := NewWorker(Config{}, &store.Store{}, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	w.acoustid = ac
	grp := localAlbumGroup{
		artist: "Test Artist",
		title:  "Test Album",
		tracks: []store.LibraryTrackRow{{Path: filepath.Join(dir, "01.flac")}},
	}
	_, ok, reason, err := w.findMatchViaAcoustID(context.Background(), grp)
	if ok {
		t.Fatalf("expected no match on transient AcoustID error")
	}
	if err == nil || reason != skipReasonLookupError {
		t.Fatalf("expected transient AcoustID error to return (%q, non-nil err), got (%q, %v)", skipReasonLookupError, reason, err)
	}
}
