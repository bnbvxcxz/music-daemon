package web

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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type recordedQuery struct {
	query string
	args  []driver.NamedValue
}

type stubSQLState struct {
	mu      sync.Mutex
	queries []recordedQuery
	onPing  func(ctx context.Context) error
	onQuery func(query string, args []driver.NamedValue) (cols []string, rows [][]driver.Value, err error)
	onExec  func(query string, args []driver.NamedValue) (sql.Result, error)
}

func (s *stubSQLState) record(query string, args []driver.NamedValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]driver.NamedValue, len(args))
	copy(cp, args)
	s.queries = append(s.queries, recordedQuery{query: query, args: cp})
}

type stubDriver struct {
	state *stubSQLState
}

func (d *stubDriver) Open(_ string) (driver.Conn, error) {
	return &stubConn{state: d.state}, nil
}

type stubConn struct {
	state *stubSQLState
}

func (c *stubConn) Prepare(_ string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *stubConn) Close() error              { return nil }
func (c *stubConn) Begin() (driver.Tx, error) { return stubTx{}, nil }

type stubTx struct{}

func (stubTx) Commit() error   { return nil }
func (stubTx) Rollback() error { return nil }

func (c *stubConn) Ping(ctx context.Context) error {
	if c.state.onPing != nil {
		return c.state.onPing(ctx)
	}
	return nil
}

func (c *stubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.state.record(query, args)
	if c.state.onQuery != nil {
		cols, rows, err := c.state.onQuery(query, args)
		if err != nil {
			return nil, err
		}
		return &stubRows{cols: cols, rows: rows}, nil
	}
	return &stubRows{}, nil
}

func (c *stubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.record(query, args)
	if c.state.onExec != nil {
		return c.state.onExec(query, args)
	}
	return driver.RowsAffected(1), nil
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

var (
	stubDriverMu  sync.Mutex
	stubDriverSeq int
)

func openStubStore(t *testing.T, state *stubSQLState) *store.Store {
	t.Helper()
	stubDriverMu.Lock()
	stubDriverSeq++
	name := "stub_web_sql_" + string(rune('a'+stubDriverSeq%26)) + "_" + t.Name()
	sql.Register(name, &stubDriver{state: state})
	stubDriverMu.Unlock()

	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db)
}

func TestTrackStreamPathUsesTrackTitleColumn(t *testing.T) {
	tmp := t.TempDir()
	audioPath := filepath.Join(tmp, "01.flac")
	if err := os.WriteFile(audioPath, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	state := &stubSQLState{
		onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "SELECT path FROM library_tracks") {
				return []string{"path"}, [][]driver.Value{{audioPath}}, nil
			}
			if strings.Contains(query, "FROM library_tracks lt") {
				cols, rows := fullTrackColsAndRow(42, audioPath, "Boris", "Pink", 450000)
				return cols, rows, nil
			}
			return nil, nil, errors.New("unexpected query: " + query)
		},
	}
	b := NewStoreBackend(context.Background(), openStubStore(t, state), nil, nil, tagger.NewPathGuard([]string{"/music"}, nil))
	gotPath, _, gotTitle, err := b.TrackStreamPath(context.Background(), 42)
	if err != nil {
		t.Fatalf("TrackStreamPath err: %v", err)
	}
	if gotPath != audioPath || gotTitle != "Pink" {
		t.Fatalf("got (%q, %q), want (%q, %q)", gotPath, gotTitle, audioPath, "Pink")
	}
}

func TestBatchUpdateTracksUsesTrackTitleAndSurfacesErrors(t *testing.T) {
	state := &stubSQLState{
		onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "SELECT path FROM library_tracks") {
				return []string{"path"}, [][]driver.Value{{"/music/a.flac"}}, nil
			}
			return []string{"v"}, nil, nil
		},
	}
	b := NewStoreBackend(context.Background(), openStubStore(t, state), nil, nil, tagger.NewPathGuard([]string{"/music"}, nil))
	n, err := b.BatchTrackAction(context.Background(), []int64{7}, "edit_tags", BatchTrackPatch{Title: "New Title"})
	if err != nil {
		t.Fatalf("BatchUpdateTracks err: %v", err)
	}
	if n != 1 {
		t.Fatalf("count = %d, want 1", n)
	}
	foundUpdate := false
	for _, q := range state.queries {
		if strings.Contains(q.query, "UPDATE library_tracks SET track_title = $1") {
			foundUpdate = true
		}
		if strings.Contains(q.query, "SET title =") {
			t.Fatalf("legacy wrong column query emitted: %s", q.query)
		}
	}
	if !foundUpdate {
		t.Fatal("expected UPDATE library_tracks SET track_title query")
	}

	stateErr := &stubSQLState{
		onQuery: state.onQuery,
		onExec: func(query string, _ []driver.NamedValue) (sql.Result, error) {
			if strings.Contains(query, "UPDATE library_tracks SET track_title") {
				return nil, errors.New("db write failed")
			}
			return driver.RowsAffected(1), nil
		},
	}
	bErr := NewStoreBackend(context.Background(), openStubStore(t, stateErr), nil, nil, tagger.NewPathGuard([]string{"/music"}, nil))
	if _, err := bErr.BatchTrackAction(context.Background(), []int64{7}, "edit_tags", BatchTrackPatch{Title: "New Title"}); err == nil {
		t.Fatal("expected error from failed track_title update")
	}
}

func TestExportMultiM3UUsesTrackTitleAndSurfacesErrors(t *testing.T) {
	state := &stubSQLState{
		onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM library_tracks lt") {
				cols, rows := fullTrackColsAndRow(1, "/music/01.flac", "Boris", "Farewell", 450000)
				return cols, rows, nil
			}
			return nil, nil, errors.New("unexpected query: " + query)
		},
	}
	b := NewStoreBackend(context.Background(), openStubStore(t, state), nil, nil, tagger.NewPathGuard([]string{"/music"}, nil))
	m3u, err := b.ExportMultiM3U(context.Background(), []int64{1}, nil)
	if err != nil {
		t.Fatalf("ExportMultiM3U err: %v", err)
	}
	if !strings.Contains(m3u, "#EXTINF:450,Boris - Farewell\n/music/01.flac") {
		t.Fatalf("unexpected m3u output:\n%s", m3u)
	}

	stateErr := &stubSQLState{
		onQuery: func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
			return nil, nil, errors.New("boom")
		},
	}
	bErr := NewStoreBackend(context.Background(), openStubStore(t, stateErr), nil, nil, tagger.NewPathGuard([]string{"/music"}, nil))
	if _, err := bErr.ExportMultiM3U(context.Background(), []int64{1}, nil); err == nil {
		t.Fatal("expected ExportMultiM3U to surface SQL error")
	}
}

func fullTrackColsAndRow(id int64, path, artist, title string, durMS int64) ([]string, [][]driver.Value) {
	now := time.Now().UTC()
	cols := []string{
		"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title",
		"disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred",
		"lyric_status", "lyric_checked_at", "search_norm", "created_at", "format",
		"bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres",
		"release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching",
	}
	row := []driver.Value{
		id, path, "", "", artist, "", title,
		int64(1), int64(1), durMS, false, false, false,
		"", nil, "", now, "flac",
		int64(900), int64(16), int64(44100), int64(1000), "",
		"", "", artist, int64(2020), now, false,
	}
	return cols, [][]driver.Value{row}
}

func TestHealthzVerifiesPostgresPing(t *testing.T) {
	okState := &stubSQLState{}
	okSrv, err := NewServer(NewStoreBackend(context.Background(), openStubStore(t, okState), nil, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	okSrv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthy /healthz = %d %q", rec.Code, rec.Body.String())
	}

	var seenDeadline bool
	failState := &stubSQLState{
		onPing: func(ctx context.Context) error {
			_, seenDeadline = ctx.Deadline()
			return errors.New("connection refused")
		},
	}
	failSrv, err := NewServer(NewStoreBackend(context.Background(), openStubStore(t, failState), nil, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	failRec := httptest.NewRecorder()
	failSrv.Handler().ServeHTTP(failRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if failRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreachable DB /healthz = %d, want 503 (%s)", failRec.Code, failRec.Body.String())
	}
	if !seenDeadline {
		t.Fatal("expected /healthz ping context to carry a short timeout deadline")
	}

	nilSrv, err := NewServer(NewStoreBackend(context.Background(), nil, nil, nil, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	nilRec := httptest.NewRecorder()
	nilSrv.Handler().ServeHTTP(nilRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil store /healthz = %d, want 503", nilRec.Code)
	}
}

func TestQueueQualityUpgradesAntiLeechGuard(t *testing.T) {
	st := openStubStore(t, &stubSQLState{})
	q := worker.NewPostgresQueue(st)
	reg := domain.NewServiceHealthRegistry()
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured:   true,
		Reachable:    true,
		NotSharing:   true,
		SharesLoaded: true,
		SharedFiles:  0,
	})
	b := NewStoreBackend(context.Background(), st, q, nil, nil)
	b.SetHealthRegistry(reg)

	n, err := b.QueueQualityUpgrades(context.Background())
	if err != nil {
		t.Fatalf("QueueQualityUpgrades err: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 upgrades queued under anti-leech guard, got %d", n)
	}
}
