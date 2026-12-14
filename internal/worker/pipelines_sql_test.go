package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type workerRecordedQuery struct {
	query string
	args  []driver.NamedValue
}

type workerStubState struct {
	mu      sync.Mutex
	queries []workerRecordedQuery
	onQuery func(query string, args []driver.NamedValue) (cols []string, rows [][]driver.Value, err error)
	onExec  func(query string, args []driver.NamedValue) (sql.Result, error)
}

func (s *workerStubState) record(query string, args []driver.NamedValue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]driver.NamedValue, len(args))
	copy(cp, args)
	s.queries = append(s.queries, workerRecordedQuery{query: query, args: cp})
}

type workerStubDriver struct{ state *workerStubState }

func (d *workerStubDriver) Open(string) (driver.Conn, error) {
	return &workerStubConn{state: d.state}, nil
}

type workerStubConn struct{ state *workerStubState }

func (c *workerStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *workerStubConn) Close() error { return nil }

type workerStubTx struct{}

func (workerStubTx) Commit() error   { return nil }
func (workerStubTx) Rollback() error { return nil }

func (c *workerStubConn) Begin() (driver.Tx, error) { return workerStubTx{}, nil }

func (c *workerStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.state.record(query, args)
	if c.state.onQuery != nil {
		cols, rows, err := c.state.onQuery(query, args)
		if err != nil {
			return nil, err
		}
		return &workerStubRows{cols: cols, rows: rows}, nil
	}
	return &workerStubRows{}, nil
}

func (c *workerStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.record(query, args)
	if c.state.onExec != nil {
		return c.state.onExec(query, args)
	}
	return driver.RowsAffected(1), nil
}

type workerStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *workerStubRows) Columns() []string { return r.cols }
func (r *workerStubRows) Close() error      { return nil }
func (r *workerStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

var (
	workerStubMu  sync.Mutex
	workerStubSeq int
)

func openWorkerStubStore(t *testing.T, state *workerStubState) *store.Store {
	t.Helper()
	workerStubMu.Lock()
	workerStubSeq++
	name := "stub_worker_sql_" + string(rune('a'+workerStubSeq%26)) + "_" + t.Name()
	sql.Register(name, &workerStubDriver{state: state})
	workerStubMu.Unlock()

	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db)
}

func TestLoadTracksForLyricsUsesPQArray(t *testing.T) {
	state := &workerStubState{
		onQuery: func(_ string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if len(args) != 1 {
				t.Fatalf("expected 1 arg, got %d", len(args))
			}
			// database/sql converts pq.Array([]string) into its Value() string representation "{/music/a.flac,/music/b.flac}".
			s, ok := args[0].Value.(string)
			if !ok || !strings.Contains(s, "/music/a.flac") {
				t.Fatalf("expected pq.Array driver.Value string, got %T (%v)", args[0].Value, args[0].Value)
			}
			return []string{"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title", "disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm", "created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres", "release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching"},
				[][]driver.Value{{int64(1), "/music/a.flac", "", "", "Boris", "Pink", "Pink", int64(1), int64(1), int64(240000), false, false, false, "", nil, "", time.Now().UTC(), "", int64(0), int64(0), int64(0), int64(0), "", "", "", "", int64(0), time.Now().UTC(), false}}, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}
	tracks, err := w.loadTracksForLyrics(context.Background(), LyricsBackfillPayload{
		Paths: []string{"/music/a.flac", "/music/b.flac"},
	})
	if err != nil {
		t.Fatalf("loadTracksForLyrics err: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Path != "/music/a.flac" {
		t.Fatalf("unexpected tracks: %+v", tracks)
	}
}

func TestUpsertMonitoredReleaseGroupHandlesPQArrayAndArtistFK(t *testing.T) {
	state := &workerStubState{
		onQuery: func(_ string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"exists"}, [][]driver.Value{{false}}, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}

	// 1. Empty ArtistMBID -> nil ($2) + pq.Array ($5).
	inserted, err := w.upsertMonitoredReleaseGroup(context.Background(), domain.ReleaseGroup{
		MBID:           "11111111-1111-1111-1111-111111111111",
		ArtistMBID:     "",
		Title:          "Test EP",
		PrimaryType:    "EP",
		SecondaryTypes: []string{"Live"},
	})
	if err != nil || !inserted {
		t.Fatalf("empty ArtistMBID: inserted=%v err=%v", inserted, err)
	}
	var rgExec *workerRecordedQuery
	for i := range state.queries {
		if strings.Contains(state.queries[i].query, "INSERT INTO release_groups") {
			rgExec = &state.queries[i]
		}
	}
	if rgExec == nil {
		t.Fatal("expected INSERT INTO release_groups")
	}
	if rgExec.args[1].Value != nil {
		t.Fatalf("expected nil artist_mbid for empty string, got %v", rgExec.args[1].Value)
	}
	if sec, ok := rgExec.args[4].Value.(string); !ok || sec != `{"Live"}` {
		t.Fatalf("expected pq.Array string {Live}, got %T (%v)", rgExec.args[4].Value, rgExec.args[4].Value)
	}

	// 2. Valid ArtistMBID -> seeds artists table before release_groups insert.
	state.queries = nil
	inserted, err = w.upsertMonitoredReleaseGroup(context.Background(), domain.ReleaseGroup{
		MBID:           "22222222-2222-2222-2222-222222222222",
		ArtistMBID:     "33333333-3333-3333-3333-333333333333",
		Title:          "Test LP",
		PrimaryType:    "Album",
		SecondaryTypes: []string{"Compilation"},
	})
	if err != nil || !inserted {
		t.Fatalf("valid ArtistMBID: inserted=%v err=%v", inserted, err)
	}
	var sawArtistSeed bool
	for _, q := range state.queries {
		if strings.Contains(q.query, "INSERT INTO artists") {
			sawArtistSeed = true
		}
	}
	if !sawArtistSeed {
		t.Fatal("expected INSERT INTO artists seed before release_groups insert")
	}
}
