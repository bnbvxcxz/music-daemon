package app

import (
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
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type appStubState struct {
	mu      sync.Mutex
	execs   []string
	onExec  func(query string) error
	onQuery func(query string) ([]string, [][]driver.Value)
}

type appStubDriver struct{ st *appStubState }

func (d *appStubDriver) Open(string) (driver.Conn, error) { return &appStubConn{st: d.st}, nil }

type appStubConn struct{ st *appStubState }

func (c *appStubConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *appStubConn) Close() error                        { return nil }
func (c *appStubConn) Begin() (driver.Tx, error)           { return &appStubTx{}, nil }
func (c *appStubConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	c.st.execs = append(c.st.execs, q)
	c.st.mu.Unlock()
	if c.st.onExec != nil {
		if err := c.st.onExec(q); err != nil {
			return nil, err
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *appStubConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.st.onQuery != nil {
		cols, rows := c.st.onQuery(q)
		return &appStubRows{cols: cols, rows: rows}, nil
	}
	return &appStubRows{}, nil
}

type appStubTx struct{}

func (t *appStubTx) Commit() error   { return nil }
func (t *appStubTx) Rollback() error { return nil }

type appStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *appStubRows) Columns() []string { return r.cols }
func (r *appStubRows) Close() error      { return nil }
func (r *appStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func openAppStubStore(t *testing.T, st *appStubState) *store.Store {
	t.Helper()
	name := "app-stub-" + t.Name()
	sql.Register(name, &appStubDriver{st: st})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db)
}

func TestSaveDirectoryConfigPrunesRemovedRootAndPreservesArtists(t *testing.T) {
	st := &appStubState{}
	s := openAppStubStore(t, st)
	b := NewStoreBackend(context.Background(), s, nil, nil, nil)

	musicDir := t.TempDir()
	stagingDir := t.TempDir()
	roDir := t.TempDir()
	b.directoryCfg = DirectoryConfig{
		MusicRoot:     musicDir,
		StagingRoot:   stagingDir,
		ReadOnlyRoots: []string{roDir},
	}

	// Remove roDir on config save -> must prune outside remaining roots without touching artists/daemon_state.
	err := b.SaveDirectoryConfig(context.Background(), DirectoryConfig{
		MusicRoot:   musicDir,
		StagingRoot: stagingDir,
	})
	if err != nil {
		t.Fatalf("SaveDirectoryConfig: %v", err)
	}
	st.mu.Lock()
	execs := append([]string(nil), st.execs...)
	st.mu.Unlock()

	var prunedTracks, deletedArtists bool
	for _, q := range execs {
		if strings.Contains(q, "DELETE FROM library_tracks WHERE NOT") {
			prunedTracks = true
		}
		if strings.Contains(q, "DELETE FROM artists") || strings.Contains(q, "DELETE FROM daemon_state") {
			deletedArtists = true
		}
	}
	if !prunedTracks {
		t.Fatalf("expected DELETE FROM library_tracks WHERE NOT when roDir was removed; execs=%v", execs)
	}
	if deletedArtists {
		t.Fatalf("must not delete artists or daemon_state when pruning removed root")
	}

	// Empty roots guard: PruneTracksOutsideRoots(nil) must be a no-op.
	st.mu.Lock()
	st.execs = nil
	st.mu.Unlock()
	if n, err := s.Tracks().PruneTracksOutsideRoots(context.Background(), nil); err != nil || n != 0 {
		t.Fatalf("PruneTracksOutsideRoots(nil) = (%d, %v), want (0, nil)", n, err)
	}
	if n, err := s.Tracks().PruneTracksOutsideRoots(context.Background(), []string{"/"}); err != nil || n != 0 {
		t.Fatalf("PruneTracksOutsideRoots(\"/\") = (%d, %v), want (0, nil)", n, err)
	}
	st.mu.Lock()
	if len(st.execs) != 0 {
		t.Fatalf("expected zero SQL execs for empty/root-slash guard, got %v", st.execs)
	}
	st.mu.Unlock()
}

func TestExportImportBackupPreservesArtistsAndRulesWithoutTracks(t *testing.T) {
	st := &appStubState{
		onQuery: func(q string) ([]string, [][]driver.Value) {
			if strings.Contains(q, "FROM artists") {
				return []string{"mbid", "name", "monitored", "last_checked_at"}, [][]driver.Value{
					{"11111111-1111-4111-8111-111111111111", "Artist One", true, nil},
					{"22222222-2222-4222-8222-222222222222", "Artist Two", false, nil},
				}
			}
			return nil, nil
		},
	}
	s := openAppStubStore(t, st)
	b := NewStoreBackend(context.Background(), s, nil, nil, nil)
	b.defaultRule = domain.MonitoringRule{Scope: "all", PrimaryTypes: []string{"Album"}}

	snap, err := b.ExportBackup(context.Background())
	if err != nil {
		t.Fatalf("ExportBackup on empty library: %v", err)
	}
	if len(snap.Artists) != 2 {
		t.Fatalf("expected 2 artists in backup, got %d", len(snap.Artists))
	}
	if snap.DefaultRule.Scope != "all" {
		t.Fatalf("expected default_monitoring_rule preserved, got %+v", snap.DefaultRule)
	}

	// Import into fresh backend with empty PathRules and verify unmonitored artist stays unmonitored.
	st.mu.Lock()
	st.execs = nil
	st.mu.Unlock()
	snap.PathRules = b.pathRules
	snap.PathRules.StandardTemplate = ""
	snap.PathRules.CompilationTemplate = ""
	snap.PathRules.SingleTemplate = ""
	if err := b.ImportBackup(context.Background(), snap); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}
	st.mu.Lock()
	execs := append([]string(nil), st.execs...)
	st.mu.Unlock()
	var savedDefRule, setUnmonitored bool
	for _, q := range execs {
		if strings.Contains(q, "daemon_state") {
			savedDefRule = true
		}
		if strings.Contains(q, "UPDATE artists SET monitored = $2") {
			setUnmonitored = true
		}
	}
	if !savedDefRule || !setUnmonitored {
		t.Fatalf("expected default rule saved (%v) and unmonitored state preserved (%v); execs=%v", savedDefRule, setUnmonitored, execs)
	}
}

func TestRecordOrganizeDBUpdatesOnPartialMove(t *testing.T) {
	musicRoot := t.TempDir()
	src1 := filepath.Join(musicRoot, "old1.flac")
	dst1 := filepath.Join(musicRoot, "Artist", "Album", "01.flac")
	src2 := filepath.Join(musicRoot, "missing2.flac")
	dst2 := filepath.Join(musicRoot, "Artist", "Album", "02.flac")
	if err := os.WriteFile(src1, []byte("flac1"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{musicRoot}, nil)
	plan := tagger.OrganizePlan{
		Actions: []tagger.OrganizeAction{
			{Status: "move", Root: musicRoot, Src: src1, Dst: dst1},
			{Status: "move", Root: musicRoot, Src: src2, Dst: dst2},
		},
	}
	moved, err := tagger.ExecuteOrganize(context.Background(), plan, guard)
	if moved != 1 || err == nil {
		t.Fatalf("ExecuteOrganize = (%d, %v), want (1, non-nil err)", moved, err)
	}

	st := &appStubState{}
	b := NewStoreBackend(context.Background(), openAppStubStore(t, st), nil, nil, guard)
	if dbErr := b.recordOrganizeDBUpdates(context.Background(), plan.Actions); dbErr != nil {
		t.Fatalf("recordOrganizeDBUpdates: %v", dbErr)
	}

	st.mu.Lock()
	execs := append([]string(nil), st.execs...)
	st.mu.Unlock()
	var updatedTrack int
	for _, q := range execs {
		if strings.Contains(q, "UPDATE library_tracks SET path = $2") {
			updatedTrack++
		}
	}
	if updatedTrack != 1 {
		t.Fatalf("expected 1 UpdateTrackPathByOldPath call for moved file, got %d (execs=%v)", updatedTrack, execs)
	}
}

func TestDeleteTrackFileWithAuditRestoresOnTxError(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "music")
	staging := filepath.Join(root, "staging")
	_ = os.MkdirAll(music, 0o755)
	_ = os.MkdirAll(staging, 0o755)

	track := filepath.Join(music, "01.flac")
	if err := os.WriteFile(track, []byte("audio-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{music, staging}, nil)
	st := &appStubState{
		onExec: func(q string) error {
			if strings.Contains(q, "DELETE FROM library_tracks") {
				return errors.New("db tx failed")
			}
			return nil
		},
	}
	b := NewStoreBackend(context.Background(), openAppStubStore(t, st), nil, nil, guard)
	err := b.deleteTrackFileWithAudit(context.Background(), 1, track, "delete", "test")
	if err == nil {
		t.Fatal("expected error from deleteTrackFileWithAudit when DB tx fails")
	}
	raw, rErr := os.ReadFile(track)
	if rErr != nil || string(raw) != "audio-data" {
		t.Fatalf("expected staged delete to be restored on tx failure: raw=%q err=%v", string(raw), rErr)
	}
}

func TestPersistUploadScanRefreshesLibrarySummaries(t *testing.T) {
	st := &appStubState{}
	b := NewStoreBackend(context.Background(), openAppStubStore(t, st), nil, nil, nil)
	b.persistUploadScan(context.Background(), "sess1", "library", []scanner.ScannedTrack{
		{Path: "/music/Artist/Album/01.flac", TrackTitle: "Song", ArtistCredit: "Artist", AlbumTitle: "Album"},
	})
	st.mu.Lock()
	execs := append([]string(nil), st.execs...)
	st.mu.Unlock()
	var refreshed bool
	for _, q := range execs {
		if strings.Contains(q, "library_album_summaries") {
			refreshed = true
			break
		}
	}
	if !refreshed {
		t.Fatalf("expected RefreshLibrarySummaries to run after persistUploadScan, execs=%v", execs)
	}
}

func TestUploadSessionCancelAndCleanupSkipsActiveJobs(t *testing.T) {
	staging := t.TempDir()
	guard := tagger.NewPathGuard([]string{staging}, nil)
	b := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	b.SetDirectoryConfig(DirectoryConfig{StagingRoot: staging})

	// 1. CancelUploadSession cancels registered job context.
	ctx, cancel := context.WithCancel(context.Background())
	unreg := b.registerUploadCancel("sess-active", cancel)
	defer unreg()
	if !b.hasActiveUploadJob("sess-active") {
		t.Fatal("expected hasActiveUploadJob=true")
	}
	b.CancelUploadSession("sess-active")
	if ctx.Err() == nil {
		t.Fatal("expected CancelUploadSession to cancel active context")
	}

	// 2. CleanupExpiredUploadSessions skips active job and recent extracting session.
	root := b.UploadRoot(context.Background())
	activeDir := filepath.Join(root, "sess-active")
	extractDir := filepath.Join(root, "sess-extracting")
	_ = os.MkdirAll(activeDir, 0o755)
	_ = os.MkdirAll(extractDir, 0o755)
	oldTS := time.Now().UTC().Add(-time.Hour)
	_ = b.SaveUploadSession(context.Background(), &UploadSession{
		ID: "sess-active", Status: "pending", CreatedAt: oldTS, UpdatedAt: oldTS,
	})
	_ = b.SaveUploadSession(context.Background(), &UploadSession{
		ID: "sess-extracting", Status: "extracting", CreatedAt: oldTS, UpdatedAt: oldTS,
	})

	removed := b.CleanupExpiredUploadSessions(context.Background())
	if removed != 0 {
		t.Fatalf("expected 0 removed for active/extracting sessions, got %d", removed)
	}
	if _, err := os.Stat(activeDir); err != nil {
		t.Fatalf("expected active session dir preserved: %v", err)
	}
	if _, err := os.Stat(extractDir); err != nil {
		t.Fatalf("expected extracting session dir preserved: %v", err)
	}
}

func TestPersistUploadScanReturnsErrorOnDBFailure(t *testing.T) {
	st := &appStubState{
		onExec: func(q string) error {
			if strings.Contains(q, "library_tracks") {
				return errors.New("persist tracks failed")
			}
			return nil
		},
	}
	b := NewStoreBackend(context.Background(), openAppStubStore(t, st), nil, nil, nil)
	err := b.persistUploadScan(context.Background(), "sess-err", "library", []scanner.ScannedTrack{
		{Path: "/music/Artist/Album/01.flac", TrackTitle: "Song", ArtistCredit: "Artist", AlbumTitle: "Album"},
	})
	if err == nil {
		t.Fatal("expected persistUploadScan to return DB error")
	}
}

func TestCatalogCacheInvalidateCompleteness(t *testing.T) {
	cc := newCatalogCache()
	idA := "11111111-1111-4111-8111-111111111111"
	idB := "22222222-2222-4222-8222-222222222222"
	cc.artists.Set(idA, ArtistDetailView{})
	cc.artists.Set(idB, ArtistDetailView{})
	cc.labels[idA] = LabelView{}
	cc.labels[idB] = LabelView{}
	cc.match = map[string]cachedMatchSearch{"q": {}}

	// Targeted invalidation clears idA from artists and labels, preserving idB and match.
	cc.invalidate(idA)
	if _, ok := cc.artists.Get(idA); ok {
		t.Fatal("expected idA evicted from artists cache")
	}
	if _, ok := cc.artists.Get(idB); !ok {
		t.Fatal("expected idB preserved in artists cache")
	}
	if _, ok := cc.labels[idA]; ok {
		t.Fatal("expected idA evicted from labels cache")
	}
	if _, ok := cc.labels[idB]; !ok {
		t.Fatal("expected idB preserved in labels cache")
	}

	// Full invalidation (no mbids) clears artists, labels, and match.
	cc.invalidate()
	if _, ok := cc.artists.Get(idB); ok {
		t.Fatal("expected full invalidate to clear artists")
	}
	if len(cc.labels) != 0 || len(cc.match) != 0 {
		t.Fatalf("expected full invalidate to clear labels (%d) and match (%d)", len(cc.labels), len(cc.match))
	}
}
