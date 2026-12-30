package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestLoadMigrationsAndRootSchemaParity(t *testing.T) {
	migs, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations() error: %v", err)
	}
	if len(migs) == 0 {
		t.Fatal("LoadMigrations() returned 0 migrations")
	}
	if migs[0].Version != 1 || migs[0].Name != "init" {
		t.Fatalf("first migration = (%d, %q), want (1, \"init\")", migs[0].Version, migs[0].Name)
	}

	rootSchema, err := os.ReadFile(filepath.Join("..", "..", "schema.sql"))
	if err != nil {
		t.Fatalf("read root schema.sql: %v", err)
	}
	var combined strings.Builder
	for i, m := range migs {
		if i > 0 {
			combined.WriteString("\n")
		}
		combined.WriteString(strings.TrimSpace(m.SQL))
	}
	if !bytes.Equal(bytes.TrimSpace(rootSchema), bytes.TrimSpace([]byte(combined.String()))) {
		t.Fatal("internal/store/migrations/*.sql has drifted from root schema.sql")
	}
}

func TestMigrateIdempotentAndRollback(t *testing.T) {
	state := &stubState{}
	db := openStubDB(t, state)
	st := New(db)
	ctx := context.Background()

	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("first Migrate() error: %v", err)
	}
	migs, _ := LoadMigrations()
	if len(state.applied) != len(migs) {
		t.Fatalf("applied versions = %v, want %d migrations", state.applied, len(migs))
	}
	execCountAfterFirst := len(state.execLog)

	// Second run must skip already-applied migration 1 and only ensure/query schema_migrations.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate() error: %v", err)
	}
	if len(state.execLog) != execCountAfterFirst+1 {
		t.Fatalf("second Migrate() executed %d statements, want 1 (ensure table only)", len(state.execLog)-execCountAfterFirst)
	}

	// Simulate an upstream SQL failure mid-migration and verify rollback prevents recording version 1.
	failState := &stubState{failOnSubstring: "CREATE TABLE IF NOT EXISTS wanted_items"}
	failDB := openStubDB(t, failState)
	if err := New(failDB).Migrate(ctx); err == nil {
		t.Fatal("expected Migrate() error on failing DDL, got nil")
	}
	if failState.applied[1] {
		t.Fatal("migration version 1 recorded despite transaction rollback")
	}
	if failState.rollbacks != 1 || failState.commits != 0 {
		t.Fatalf("tx rollbacks=%d commits=%d, want 1 and 0", failState.rollbacks, failState.commits)
	}
}

func TestMigrateRejectsNewerSchemaVersion(t *testing.T) {
	state := &stubState{
		applied: map[int]bool{1: true, 9999: true},
	}
	db := openStubDB(t, state)
	err := New(db).Migrate(t.Context())
	if err == nil {
		t.Fatal("expected Migrate() to fail when DB schema version is newer than binary")
	}
	if !strings.Contains(err.Error(), "9999") {
		t.Fatalf("expected error to mention newer schema version 9999, got: %v", err)
	}
}

type stubState struct {
	mu              sync.Mutex
	applied         map[int]bool
	pendingApplied  map[int]bool
	execLog         []string
	failOnSubstring string
	commits         int
	rollbacks       int
}

var (
	stubDriverOnce sync.Once
	stubDriversMu  sync.Mutex
	stubStates     = map[string]*stubState{}
)

func openStubDB(t *testing.T, state *stubState) *sql.DB {
	t.Helper()
	stubDriverOnce.Do(func() {
		sql.Register("store-stub", &stubDriver{})
	})
	dsn := t.Name()
	stubDriversMu.Lock()
	stubStates[dsn] = state
	stubDriversMu.Unlock()

	db, err := sql.Open("store-stub", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		stubDriversMu.Lock()
		delete(stubStates, dsn)
		stubDriversMu.Unlock()
	})
	return db
}

type stubDriver struct{}

func (d *stubDriver) Open(name string) (driver.Conn, error) {
	stubDriversMu.Lock()
	state := stubStates[name]
	stubDriversMu.Unlock()
	if state == nil {
		return nil, errors.New("missing stub state")
	}
	return &stubConn{state: state}, nil
}

type stubConn struct {
	state *stubState
	inTx  bool
}

func (c *stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *stubConn) Close() error                        { return nil }

func (c *stubConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *stubConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.inTx = true
	c.state.pendingApplied = make(map[int]bool, len(c.state.applied))
	for k, v := range c.state.applied {
		c.state.pendingApplied[k] = v
	}
	return &stubTx{conn: c}, nil
}

func (c *stubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if c.state.failOnSubstring != "" && strings.Contains(query, c.state.failOnSubstring) {
		return nil, errors.New("injected SQL failure")
	}
	c.state.execLog = append(c.state.execLog, query)

	if strings.Contains(query, "INSERT INTO schema_migrations") && len(args) >= 1 {
		if ver, ok := args[0].Value.(int64); ok {
			if c.inTx {
				c.state.pendingApplied[int(ver)] = true
			} else {
				if c.state.applied == nil {
					c.state.applied = map[int]bool{}
				}
				c.state.applied[int(ver)] = true
			}
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *stubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	if strings.Contains(query, "pg_advisory_lock") || strings.Contains(query, "pg_advisory_unlock") {
		return &stubRows{}, nil
	}
	if !strings.Contains(query, "SELECT version FROM schema_migrations") {
		return nil, errors.New("unexpected query")
	}
	versions := make([]int, 0, len(c.state.applied))
	for ver, ok := range c.state.applied {
		if ok {
			versions = append(versions, ver)
		}
	}
	return &stubRows{versions: versions}, nil
}

type stubTx struct {
	conn *stubConn
}

func (tx *stubTx) Commit() error {
	tx.conn.state.mu.Lock()
	defer tx.conn.state.mu.Unlock()
	tx.conn.state.applied = tx.conn.state.pendingApplied
	tx.conn.state.pendingApplied = nil
	tx.conn.inTx = false
	tx.conn.state.commits++
	return nil
}

func (tx *stubTx) Rollback() error {
	tx.conn.state.mu.Lock()
	defer tx.conn.state.mu.Unlock()
	tx.conn.state.pendingApplied = nil
	tx.conn.inTx = false
	tx.conn.state.rollbacks++
	return nil
}

type stubRows struct {
	versions []int
	idx      int
}

func (r *stubRows) Columns() []string { return []string{"version"} }
func (r *stubRows) Close() error      { return nil }

func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.versions) {
		return io.EOF
	}
	dest[0] = int64(r.versions[r.idx])
	r.idx++
	return nil
}

func TestStoreSQLFixesAndNilGuards(t *testing.T) {
	ctx := context.Background()

	// 1. Nil DB guards on pgTrackRepo methods must not panic.
	nilStore := New(nil)
	if cnt, err := nilStore.Tracks().CountTracks(ctx); err != nil || cnt != 0 {
		t.Fatalf("CountTracks(nil) = (%d, %v)", cnt, err)
	}
	if err := nilStore.Tracks().PersistScannedTracks(ctx, []ScannedTrackInput{{Path: "/a.flac"}}); err != nil {
		t.Fatalf("PersistScannedTracks(nil): %v", err)
	}
	if err := nilStore.Tracks().PersistScannedTrackMeta(ctx, []ScannedTrackInput{{Path: "/a.flac"}}); err != nil {
		t.Fatalf("PersistScannedTrackMeta(nil): %v", err)
	}
	if n, err := nilStore.Tracks().PruneMissingTracks(ctx, []string{"/a.flac"}); err != nil || n != 0 {
		t.Fatalf("PruneMissingTracks(nil) = (%d, %v)", n, err)
	}
	if n, err := nilStore.Tracks().PruneMissingTracksForRoot(ctx, "/m", []string{"/m/a.flac"}); err != nil || n != 0 {
		t.Fatalf("PruneMissingTracksForRoot(nil) = (%d, %v)", n, err)
	}

	// 2. Capture SQL statements and args to verify fixed queries.
	type capturedCall struct {
		query string
		args  []driver.Value
	}
	var mu sync.Mutex
	var calls []capturedCall
	var boolResult bool
	var int1, int2 int
	var strResult string

	sql.Register("store-batch1-verify", &fnDriver{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			vals := make([]driver.Value, len(args))
			for i, a := range args {
				vals[i] = a.Value
			}
			calls = append(calls, capturedCall{query: query, args: vals})
			mu.Unlock()
			return driver.RowsAffected(1), nil
		},
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			vals := make([]driver.Value, len(args))
			for i, a := range args {
				vals[i] = a.Value
			}
			calls = append(calls, capturedCall{query: query, args: vals})
			mu.Unlock()
			switch {
			case strings.Contains(query, "SELECT attempts, max_attempts FROM jobs"):
				return &fnRows{cols: []string{"attempts", "max_attempts"}, rows: [][]driver.Value{{int64(int1), int64(int2)}}}, nil
			case strings.Contains(query, "SELECT EXISTS"):
				return &fnRows{cols: []string{"exists"}, rows: [][]driver.Value{{boolResult}}}, nil
			case strings.Contains(query, "FROM releases"):
				return &fnRows{cols: []string{"title", "track_count"}, rows: [][]driver.Value{{strResult, int64(int1)}}}, nil
			default:
				return &fnRows{cols: []string{"id"}}, nil
			}
		},
	})

	db, err := sql.Open("store-batch1-verify", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := New(db)

	// UpsertNewMonitoredReleaseGroup: no sort_name, non-nil array for nil SecondaryTypes.
	boolResult = false
	created, err := st.Artists().UpsertNewMonitoredReleaseGroup(ctx, domain.ReleaseGroup{
		MBID:       "11111111-1111-4111-8111-111111111111",
		ArtistMBID: "22222222-2222-4222-8222-222222222222",
		Title:      "Test LP",
	})
	if err != nil || !created {
		t.Fatalf("UpsertNewMonitoredReleaseGroup = (%v, %v)", created, err)
	}

	// GetReleaseWithTrackCount: queries releases.track_count (not release_tracks).
	strResult, int1 = "Edition", 12
	title, cnt, ok, err := st.Artists().GetReleaseWithTrackCount(ctx, "33333333-3333-4333-8333-333333333333")
	if err != nil || !ok || title != "Edition" || cnt != 12 {
		t.Fatalf("GetReleaseWithTrackCount = (%q, %d, %v, %v)", title, cnt, ok, err)
	}

	// ListTracksByPaths: includes FROM library_tracks lt and LEFT JOIN library_track_meta m.
	if _, err := st.Tracks().ListTracksByPaths(ctx, []string{"/music/01.flac"}); err != nil {
		t.Fatalf("ListTracksByPaths: %v", err)
	}

	// UpsertTrackMetaBatchEdit: empty strings passed directly (not NULLIF).
	if err := st.Tracks().UpsertTrackMetaBatchEdit(ctx, "/music/01.flac", "", "", 2024); err != nil {
		t.Fatalf("UpsertTrackMetaBatchEdit: %v", err)
	}

	// pgJobRepo.Fail when attempts >= maxAttempts returns nil on UPDATE success.
	int1, int2 = 3, 3
	if err := st.Jobs().Fail(ctx, 42, "boom", time.Now()); err != nil {
		t.Fatalf("Jobs().Fail returned unexpected error: %v", err)
	}
	if err := st.Jobs().Complete(ctx, 42); err != nil {
		t.Fatalf("Jobs().Complete returned unexpected error: %v", err)
	}
	if err := st.Jobs().Defer(ctx, 42, time.Now().Add(time.Minute), "defer"); err != nil {
		t.Fatalf("Jobs().Defer returned unexpected error: %v", err)
	}

	// Item 3 regression checks: SetReleaseGroupMonitored, PruneExpiredRejectedSources, SetTrackStarred,
	// ListLibraryArtistMBIDsNeedingSync, ListAlbumsPage(GroupByRG), ListMonitoredReleaseGroupsPartialPage.
	if err := st.Artists().SetReleaseGroupMonitored(ctx, "11111111-1111-4111-8111-111111111111", false); err != nil {
		t.Fatalf("SetReleaseGroupMonitored: %v", err)
	}
	if _, err := st.Wanted().PruneExpiredRejectedSources(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("PruneExpiredRejectedSources: %v", err)
	}
	if err := st.Tracks().SetTrackStarred(ctx, 1, true); err != nil {
		t.Fatalf("SetTrackStarred: %v", err)
	}
	if _, err := st.Artists().ListLibraryArtistMBIDsNeedingSync(ctx, time.Hour, 5); err != nil {
		t.Fatalf("ListLibraryArtistMBIDsNeedingSync: %v", err)
	}
	// Item 16 regression checks: single-UPDATE UpdateTrackBatchEdit, tx DeleteMonitoringPreset,
	// TEMP+COPY PruneMissingTracks/PruneMissingTracksForRoot, and keyset cursors.
	if err := st.Tracks().UpdateTrackBatchEdit(ctx, 1, "T", "A", "Alb", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatalf("UpdateTrackBatchEdit: %v", err)
	}
	if err := st.Artists().DeleteMonitoringPreset(ctx, 5); err != nil {
		t.Fatalf("DeleteMonitoringPreset: %v", err)
	}
	if _, err := st.Tracks().PruneMissingTracks(ctx, []string{"/music/a.flac"}); err != nil {
		t.Fatalf("PruneMissingTracks: %v", err)
	}
	if _, err := st.Tracks().PruneMissingTracksForRoot(ctx, "/music", []string{"/music/a.flac"}); err != nil {
		t.Fatalf("PruneMissingTracksForRoot: %v", err)
	}
	if k := nextAlbumSummaryCursor("alb_artist", AlbumPageRow{AlbumArtist: "B", Title: "T"}, "k1"); k == "" {
		t.Fatal("expected non-empty album summary cursor")
	} else if _, _, ok := albumSummaryKeyset("alb_artist", "DESC", k, 1); !ok {
		t.Fatal("expected albumSummaryKeyset to parse 3-part cursor")
	}
	if cnt, ln, rn, ok := genreKeysetParts(encodeKeysetCursor("10", "rock", "Rock")); !ok || cnt != 10 || ln != "rock" || rn != "Rock" {
		t.Fatalf("genreKeysetParts = (%d, %q, %q, %v)", cnt, ln, rn, ok)
	}
	// Item 17 regression checks: StopSummaryScheduler, ListReleaseGroupsByMBIDs, CancelWantedBatch, shared _lib_summary_base.
	if _, err := st.Artists().ListReleaseGroupsByMBIDs(ctx, []string{"11111111-1111-4111-8111-111111111111"}); err != nil {
		t.Fatalf("ListReleaseGroupsByMBIDs: %v", err)
	}
	if err := st.Wanted().CancelWantedBatch(ctx, []int64{1, 2}, "pruned"); err != nil {
		t.Fatalf("CancelWantedBatch: %v", err)
	}
	if err := st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		t.Fatalf("RefreshLibrarySummaries: %v", err)
	}
	st.StopSummaryScheduler()
	// Item 18 regression checks: prune TTL methods, UpdateTrackPath sidecars, ListRootCounts escaped LIKE, ListWantedReleaseGroupStatuses.
	if _, err := st.Wanted().PruneOldSlskdTransferHistory(ctx, 24*time.Hour); err != nil {
		t.Fatalf("PruneOldSlskdTransferHistory: %v", err)
	}
	if _, err := st.Wanted().PruneExpiredMetadataRefreshLeases(ctx, time.Now().UTC()); err != nil {
		t.Fatalf("PruneExpiredMetadataRefreshLeases: %v", err)
	}
	if err := st.Tracks().UpdateTrackPathByOldPath(ctx, "/music/a.flac", "/music/b.flac"); err != nil {
		t.Fatalf("UpdateTrackPathByOldPath: %v", err)
	}
	if _, err := st.Tracks().ListRootCounts(ctx, []string{"/music"}); err != nil {
		t.Fatalf("ListRootCounts: %v", err)
	}
	if _, err := st.Wanted().ListWantedReleaseGroupStatuses(ctx); err != nil {
		t.Fatalf("ListWantedReleaseGroupStatuses: %v", err)
	}
	_, _, _, _ = st.Tracks().ListAlbumsPageWithCursor(ctx, AlbumPageQuery{GroupByRG: true, Limit: 10})
	_, _ = st.Artists().ListMonitoredReleaseGroupsPartialPage(ctx, "", 10, 0)
	if err := st.InTx(ctx, "tx conn check", func(txStore *Store) error {
		if txStore.State().(*pgStateRepo).db != txStore.conn() {
			t.Fatal("State() did not use tx conn")
		}
		if txStore.Jobs().(*pgJobRepo).db != txStore.conn() {
			t.Fatal("Jobs() did not use tx conn")
		}
		if txStore.Artists().(*pgArtistRepo).db != txStore.conn() {
			t.Fatal("Artists() did not use tx conn")
		}
		if txStore.Wanted().(*pgWantedRepo).db != txStore.conn() {
			t.Fatal("Wanted() did not use tx conn")
		}
		if txStore.ProviderBudget().db != txStore.conn() {
			t.Fatal("ProviderBudget() did not use tx conn")
		}
		return nil
	}); err != nil {
		t.Fatalf("InTx: %v", err)
	}

	// HasActiveWantedForRecording returns (true, nil) when recording_mbid exists, and uses kind = 'recording'.
	boolResult = true
	if has, err := st.Wanted().HasActiveWantedForRecording(ctx, "44444444-4444-4444-8444-444444444444", "A", "T"); err != nil || !has {
		t.Fatalf("HasActiveWantedForRecording(hit) = (%v, %v)", has, err)
	}
	boolResult = false
	if has, err := st.Wanted().HasActiveWantedForRecording(ctx, "", "Artist", "Title"); err != nil || has {
		t.Fatalf("HasActiveWantedForRecording(miss) = (%v, %v)", has, err)
	}
	if has, err := st.Wanted().HasAnyWantedForRecording(ctx, "", "Artist", "Title"); err != nil || has {
		t.Fatalf("HasAnyWantedForRecording(miss) = (%v, %v)", has, err)
	}
	if has, err := st.Wanted().HasNonFailedWantedForRecording(ctx, "", "Artist", "Title"); err != nil || has {
		t.Fatalf("HasNonFailedWantedForRecording(miss) = (%v, %v)", has, err)
	}

	mu.Lock()
	defer mu.Unlock()
	var sawArtistsNoSort, sawRGArray, sawReleasesTrackCount, sawJoinMeta, sawBatchMeta, sawKindRec, sawJobFencing, sawItem3Checks, sawItem16Checks int
	for _, c := range calls {
		switch {
		case strings.Contains(c.query, "UPDATE library_tracks SET track_title =") && strings.Contains(c.query, "artist_credit =") && strings.Contains(c.query, "album_title ="):
			sawItem16Checks++
		case strings.Contains(c.query, "CREATE TEMP TABLE _keep_paths"):
			sawItem16Checks++
		case strings.Contains(c.query, "CREATE TEMP TABLE _lib_summary_base"):
			sawItem16Checks++
		case strings.Contains(c.query, "UPDATE track_lyrics_meta SET path"):
			sawItem16Checks++
		case strings.Contains(c.query, "DELETE FROM slskd_transfer_history WHERE created_at"):
			sawItem16Checks++
		case strings.Contains(c.query, "DELETE FROM metadata_refresh_leases WHERE"):
			if strings.Contains(c.query, "lease_until") || !strings.Contains(c.query, "expires_at") {
				t.Fatalf("PruneExpiredMetadataRefreshLeases query wrong (expected expires_at): %s", c.query)
			}
			sawItem16Checks++
		case strings.Contains(c.query, "DISTINCT ON (rg_id)"):
			sawItem16Checks++
		case strings.Contains(c.query, "INSERT INTO daemon_state"):
			if strings.Contains(c.query, "value_json") {
				t.Fatalf("SetReleaseGroupMonitored still uses value_json: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "DELETE FROM rejected_sources"):
			if !strings.Contains(c.query, "cooldown_until") || strings.Contains(c.query, "expires_at") {
				t.Fatalf("PruneExpiredRejectedSources query wrong: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "UPDATE library_stats_rollup SET starred_tracks"):
			if strings.Contains(c.query, "updated_at") {
				t.Fatalf("SetTrackStarred still references updated_at: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "FROM library_track_meta WHERE album_artist_mbid <> ''"):
			if !strings.Contains(c.query, "FROM library_track_meta WHERE artist_mbid <> ''") {
				t.Fatalf("ListLibraryArtistMBIDsNeedingSync missing artist_mbid <> '': %s", c.query)
			}
			if strings.Contains(c.query, "FROM library_tracks WHERE artist_mbid") {
				t.Fatalf("ListLibraryArtistMBIDsNeedingSync references non-existent library_tracks.artist_mbid: %s", c.query)
			}
			if !strings.Contains(c.query, "JOIN releases r ON r.mbid = lt.release_mbid") || !strings.Contains(c.query, "JOIN release_groups rg ON rg.mbid = r.release_group_mbid") {
				t.Fatalf("ListLibraryArtistMBIDsNeedingSync must join releases and release_groups for artist_mbid: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "m.release_group_mbid") && strings.Contains(c.query, "'rg:' ||"):
			if strings.Contains(c.query, "m.release_group_mbid IS NOT NULL") {
				t.Fatalf("ListAlbumsPage still checks m.release_group_mbid IS NOT NULL: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "LEFT JOIN LATERAL") && strings.Contains(c.query, "FROM release_groups rg"):
			if strings.Contains(c.query, "rel.mbid, rel.track_count\n\t\tHAVING") {
				t.Fatalf("ListMonitoredReleaseGroupsPartialPage still groups outer query by rel.mbid: %s", c.query)
			}
			sawItem3Checks++
		case strings.Contains(c.query, "UPDATE jobs") && strings.Contains(c.query, "status = 'running'"):
			sawJobFencing++
			if strings.Contains(c.query, "attempts - 1") && strings.Contains(c.query, "attempts < max_attempts") {
				t.Fatalf("Defer should not restrict attempts < max_attempts: %s", c.query)
			}
		case strings.Contains(c.query, "INSERT INTO artists"):
			if strings.Contains(c.query, "sort_name") {
				t.Fatalf("artists insert still references sort_name: %s", c.query)
			}
			sawArtistsNoSort++
		case strings.Contains(c.query, "INSERT INTO release_groups"):
			if len(c.args) < 5 || c.args[4] == nil || c.args[4] == "" {
				t.Fatalf("expected non-nil empty array for secondary_types, got %#v", c.args)
			}
			sawRGArray++
		case strings.Contains(c.query, "FROM releases"):
			if strings.Contains(c.query, "release_tracks") {
				t.Fatalf("GetReleaseWithTrackCount still joins non-existent release_tracks: %s", c.query)
			}
			sawReleasesTrackCount++
		case strings.Contains(c.query, "WHERE lt.path = ANY($1)"):
			if !strings.Contains(c.query, "FROM library_tracks lt") || !strings.Contains(c.query, "LEFT JOIN library_track_meta m") {
				t.Fatalf("ListTracksByPaths missing lt alias or meta join: %s", c.query)
			}
			sawJoinMeta++
		case strings.Contains(c.query, "INSERT INTO library_track_meta"):
			if strings.Contains(c.query, "VALUES ($1, NULLIF") {
				t.Fatalf("UpsertTrackMetaBatchEdit still uses NULLIF in VALUES: %s", c.query)
			}
			sawBatchMeta++
		case strings.Contains(c.query, "FROM wanted_items") && strings.Contains(c.query, "LOWER("):
			if !strings.Contains(c.query, "kind = 'recording'") {
				t.Fatalf("recording fallback query missing kind = 'recording': %s", c.query)
			}
			sawKindRec++
		}
	}
	if sawArtistsNoSort == 0 || sawRGArray == 0 || sawReleasesTrackCount == 0 || sawJoinMeta == 0 || sawBatchMeta == 0 || sawKindRec < 3 || sawJobFencing < 3 || sawItem3Checks < 6 || sawItem16Checks < 3 {
		t.Fatalf("missing expected query checks: artists=%d rg=%d rel=%d join=%d batch=%d kindRec=%d jobFencing=%d item3=%d item16=%d",
			sawArtistsNoSort, sawRGArray, sawReleasesTrackCount, sawJoinMeta, sawBatchMeta, sawKindRec, sawJobFencing, sawItem3Checks, sawItem16Checks)
	}
}

type fnDriver struct {
	execFn  func(string, []driver.NamedValue) (driver.Result, error)
	queryFn func(string, []driver.NamedValue) (driver.Rows, error)
}

func (d *fnDriver) Open(string) (driver.Conn, error) { return &fnConn{d: d}, nil }

type fnConn struct{ d *fnDriver }

func (c *fnConn) Prepare(string) (driver.Stmt, error) { return &fnStmt{}, nil }

type fnStmt struct{}

func (s *fnStmt) Close() error                               { return nil }
func (s *fnStmt) NumInput() int                              { return -1 }
func (s *fnStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(0), nil }
func (s *fnStmt) Query([]driver.Value) (driver.Rows, error)  { return &fnRows{}, nil }
func (c *fnConn) Close() error                               { return nil }
func (c *fnConn) Begin() (driver.Tx, error)                  { return &fnTx{}, nil }
func (c *fnConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.d.execFn(q, args)
}

func (c *fnConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.d.queryFn(q, args)
}

type fnTx struct{}

func (t *fnTx) Commit() error   { return nil }
func (t *fnTx) Rollback() error { return nil }

type fnRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fnRows) Columns() []string { return r.cols }
func (r *fnRows) Close() error      { return nil }

func (r *fnRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestWithDSNStatementTimeout(t *testing.T) {
	cases := []struct {
		name    string
		dsn     string
		timeout time.Duration
		want    string
	}{
		{
			name:    "postgres URL without timeout",
			dsn:     "postgres://user:pass@localhost:5432/music?sslmode=disable",
			timeout: 45 * time.Second,
			want:    "postgres://user:pass@localhost:5432/music?sslmode=disable&statement_timeout=45000",
		},
		{
			name:    "key-value DSN without timeout",
			dsn:     "host=localhost dbname=music sslmode=disable",
			timeout: 60 * time.Second,
			want:    "host=localhost dbname=music sslmode=disable statement_timeout=60000",
		},
		{
			name:    "existing statement_timeout preserved",
			dsn:     "postgres://user:pass@localhost:5432/music?statement_timeout=15000",
			timeout: 60 * time.Second,
			want:    "postgres://user:pass@localhost:5432/music?statement_timeout=15000",
		},
		{
			name:    "zero timeout leaves DSN unchanged",
			dsn:     "postgres://user:pass@localhost:5432/music?sslmode=disable",
			timeout: 0,
			want:    "postgres://user:pass@localhost:5432/music?sslmode=disable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := WithDSNStatementTimeout(tc.dsn, tc.timeout)
			if got != tc.want {
				t.Fatalf("WithDSNStatementTimeout(%q, %v) = %q, want %q", tc.dsn, tc.timeout, got, tc.want)
			}
		})
	}
}
