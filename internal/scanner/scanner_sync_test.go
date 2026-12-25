package scanner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type syncStubState struct {
	mu    sync.Mutex
	execs []string
	args  [][]driver.NamedValue
}

type syncStubDriver struct{ state *syncStubState }

func (d *syncStubDriver) Open(string) (driver.Conn, error) { return &syncStubConn{state: d.state}, nil }

type syncStubConn struct{ state *syncStubState }

type syncStubStmt struct{}

func (syncStubStmt) Close() error                                    { return nil }
func (syncStubStmt) NumInput() int                                   { return -1 }
func (syncStubStmt) Exec([]driver.Value) (driver.Result, error)      { return driver.RowsAffected(0), nil }
func (syncStubStmt) Query([]driver.Value) (driver.Rows, error)       { return &syncStubRows{}, nil }

func (c *syncStubConn) Prepare(string) (driver.Stmt, error) {
	return syncStubStmt{}, nil
}
func (c *syncStubConn) Close() error { return nil }

type syncStubTx struct{}

func (syncStubTx) Commit() error   { return nil }
func (syncStubTx) Rollback() error { return nil }

func (c *syncStubConn) Begin() (driver.Tx, error) { return syncStubTx{}, nil }
func (c *syncStubConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &syncStubRows{}, nil
}

func (c *syncStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	c.state.execs = append(c.state.execs, query)
	cp := make([]driver.NamedValue, len(args))
	copy(cp, args)
	c.state.args = append(c.state.args, cp)
	c.state.mu.Unlock()
	return driver.RowsAffected(2), nil
}

type syncStubRows struct{}

func (r *syncStubRows) Columns() []string         { return nil }
func (r *syncStubRows) Close() error              { return nil }
func (r *syncStubRows) Next([]driver.Value) error { return io.EOF }

var (
	syncStubMu  sync.Mutex
	syncStubSeq int
)

func openSyncStubStore(t *testing.T, state *syncStubState) *store.Store {
	t.Helper()
	syncStubMu.Lock()
	syncStubSeq++
	name := "stub_scanner_sync_" + string(rune('a'+syncStubSeq%26)) + "_" + t.Name()
	sql.Register(name, &syncStubDriver{state: state})
	syncStubMu.Unlock()
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db)
}

func TestPruneMissingTracksAndPersistTrackMeta(t *testing.T) {
	state := &syncStubState{}
	st := openSyncStubStore(t, state)

	// Empty slice must be a safe no-op.
	n, err := PruneMissingTracks(context.Background(), st, nil)
	if err != nil || n != 0 {
		t.Fatalf("empty PruneMissingTracks = (%d, %v), want (0, nil)", n, err)
	}
	if len(state.execs) != 0 {
		t.Fatalf("expected 0 SQL execs on empty scan, got %d", len(state.execs))
	}

	// Non-empty slice prunes library_tracks, library_track_meta, and loudness_cache with pq.Array.
	tracks := []ScannedTrack{
		{Path: "/music/a.flac", Genres: []string{"Rock", "Noise"}, Year: 2005, AlbumArtist: "Boris", BitrateKbps: 900, BitDepth: 16, SampleRate: 44100},
		{Path: "/music/a.flac"}, // duplicate path deduplicated
	}
	n, err = PruneMissingTracks(context.Background(), st, tracks)
	if err != nil || n != 2 {
		t.Fatalf("PruneMissingTracks = (%d, %v), want (2, nil)", n, err)
	}
	if len(state.execs) < 5 || !strings.Contains(state.execs[0], "CREATE TEMP TABLE _keep_paths") || !strings.Contains(state.execs[1], "DELETE FROM library_tracks lt WHERE NOT EXISTS") {
		t.Fatalf("unexpected prune execs: %+v", state.execs)
	}

	// PersistTrackMeta creates table and upserts genres/year/album_artist.
	state.execs = nil
	state.args = nil
	if err := PersistTrackMeta(context.Background(), st, tracks[:1]); err != nil {
		t.Fatalf("PersistTrackMeta err: %v", err)
	}
	if len(state.execs) != 1 || !strings.Contains(state.execs[0], "INSERT INTO library_track_meta") {
		t.Fatalf("unexpected PersistTrackMeta execs: %+v", state.execs)
	}
	if vals := parsePGArrayArg(state.args[0][6].Value); len(vals) != 1 || vals[0] != "Rock; Noise" {
		t.Fatalf("genres arg = %v, want %q", state.args[0][6].Value, "Rock; Noise")
	}
}
