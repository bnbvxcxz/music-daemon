package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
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

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/web"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestLoadConfigAndRunGracefulShutdown(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":    "postgres://user:pass@localhost/music",
		"HTTP_ADDR":       "127.0.0.1:0",
		"MUSIC_ROOT":      t.TempDir(),
		"READ_ONLY_ROOTS": t.TempDir(),
		"STAGING_ROOT":    t.TempDir(),
	}
	cfg, err := loadConfig([]string{"--monitor-interval=1h"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.DatabaseURL != env["DATABASE_URL"] || cfg.MonitorInterval != time.Hour {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	db := openDaemonStubDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, cfg, db, func(addr string) {
			readyCh <- addr
		})
	}()

	var addr string
	select {
	case addr = <-readyCh:
	case err := <-errCh:
		t.Fatalf("run exited early: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server ready")
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		t.Fatalf("new request /healthz: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("expected clean shutdown, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}
}

var daemonStubOnce sync.Once

func openDaemonStubDB(t *testing.T) *sql.DB {
	t.Helper()
	daemonStubOnce.Do(func() { sql.Register("daemon-stub", &daemonStubDriver{}) })
	db, err := sql.Open("daemon-stub", t.Name())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type daemonStubDriver struct{}

func (d *daemonStubDriver) Open(string) (driver.Conn, error) { return &daemonStubConn{}, nil }

type daemonStubConn struct{}

func (c *daemonStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *daemonStubConn) Close() error              { return nil }
func (c *daemonStubConn) Begin() (driver.Tx, error) { return &daemonStubTx{}, nil }

func (c *daemonStubConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

func (c *daemonStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "SELECT version FROM schema_migrations") {
		return &daemonStubRows{cols: []string{"version"}}, nil
	}
	if strings.Contains(query, "FROM daemon_state") {
		return &daemonStubRows{cols: []string{"value"}}, nil
	}
	if strings.Contains(query, "FOR UPDATE SKIP LOCKED") {
		return &daemonStubRows{cols: []string{"id", "kind", "payload", "status", "attempts", "max_attempts", "run_at"}}, nil
	}
	return &daemonStubRows{}, nil
}

type daemonStubTx struct{}

func (t *daemonStubTx) Commit() error   { return nil }
func (t *daemonStubTx) Rollback() error { return nil }

type daemonStubRows struct{ cols []string }

func (r *daemonStubRows) Columns() []string         { return r.cols }
func (r *daemonStubRows) Close() error              { return nil }
func (r *daemonStubRows) Next([]driver.Value) error { return io.EOF }

func TestRunSubcommandsStatusAndBackup(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":    "postgres://user:pass@localhost/music",
		"MUSIC_ROOT":      t.TempDir(),
		"READ_ONLY_ROOTS": t.TempDir(),
		"STAGING_ROOT":    t.TempDir(),
	}
	for _, sub := range []string{"status", "backup"} {
		cfg, err := loadConfig([]string{sub}, func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("loadConfig(%s): %v", sub, err)
		}
		if cfg.Subcommand != sub {
			t.Fatalf("expected subcommand %s, got %q", sub, cfg.Subcommand)
		}
		db := openDaemonStubDB(t)
		var buf bytes.Buffer
		if err := runSubcommand(context.Background(), cfg.Subcommand, cfg, db, &buf); err != nil {
			t.Fatalf("runSubcommand(%s): %v", sub, err)
		}
		if !strings.Contains(buf.String(), "{") {
			t.Fatalf("expected JSON output for %s, got %q", sub, buf.String())
		}
	}
}

func TestInitStoreFailFastValidation(t *testing.T) {
	if _, err := initStore(context.Background(), appConfig{MusicRoot: ""}, openDaemonStubDB(t)); err == nil {
		t.Fatal("expected error for empty MUSIC_ROOT")
	}
	if _, err := initStore(context.Background(), appConfig{MusicRoot: t.TempDir()}, nil); err == nil {
		t.Fatal("expected error for nil db")
	}
}

func TestApplySavedRuntimeConfig(t *testing.T) {
	savedDirs, _ := json.Marshal(web.DirectoryConfig{
		MusicRoot:     "/persisted/music",
		StagingRoot:   "/persisted/staging",
		ReadOnlyRoots: []string{"/persisted/ro"},
	})
	savedDL, _ := json.Marshal(web.DownloaderConfig{
		SlskdURL:    "http://persisted-slskd:5030",
		YtdlpBin:    "/usr/local/bin/yt-dlp",
		SubsonicURL: "http://persisted-subsonic:4533",
	})
	sql.Register("daemon-saved-cfg-stub", &savedCfgDriver{
		values: map[string]string{
			store.StateKeyDirectoryConfig:  string(savedDirs),
			store.StateKeyDownloaderConfig: string(savedDL),
		},
	})
	db, err := sql.Open("daemon-saved-cfg-stub", "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := applySavedRuntimeConfig(context.Background(), appConfig{
		MusicRoot:     "/env/music",
		StagingRoot:   "/env/staging",
		QuarantineDir: "/env/staging/quarantine",
	}, store.New(db))
	if cfg.MusicRoot != "/persisted/music" || cfg.StagingRoot != "/persisted/staging" || cfg.QuarantineDir != "/persisted/staging/quarantine" {
		t.Fatalf("directory_config not applied: %+v", cfg)
	}
	if len(cfg.ReadOnlyRoots) != 1 || cfg.ReadOnlyRoots[0] != "/persisted/ro" {
		t.Fatalf("read_only_roots not applied: %+v", cfg.ReadOnlyRoots)
	}
	if cfg.SlskdURL != "http://persisted-slskd:5030" || cfg.YtdlpBin != "/usr/local/bin/yt-dlp" || cfg.SubsonicURL != "http://persisted-subsonic:4533" {
		t.Fatalf("downloader_config not applied: %+v", cfg)
	}
}

type savedCfgDriver struct{ values map[string]string }

func (d *savedCfgDriver) Open(string) (driver.Conn, error) {
	return &savedCfgConn{values: d.values}, nil
}

type savedCfgConn struct{ values map[string]string }

func (c *savedCfgConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *savedCfgConn) Close() error              { return nil }
func (c *savedCfgConn) Begin() (driver.Tx, error) { return &daemonStubTx{}, nil }

func (c *savedCfgConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

func (c *savedCfgConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) > 0 {
		if k, ok := args[0].Value.(string); ok {
			if v, found := c.values[k]; found {
				return &savedCfgRows{val: v}, nil
			}
		}
	}
	return &daemonStubRows{cols: []string{"value", "updated_at"}}, nil
}

type savedCfgRows struct {
	val  string
	done bool
}

func (r *savedCfgRows) Columns() []string { return []string{"value", "updated_at"} }
func (r *savedCfgRows) Close() error      { return nil }

func (r *savedCfgRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	dest[1] = time.Now().UTC()
	return nil
}

func TestHealthcheckFlagAndProbe(t *testing.T) {
	cfg, err := loadConfig([]string{"--healthcheck", "--http-addr=127.0.0.1:9090"}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("loadConfig --healthcheck: %v", err)
	}
	if !cfg.Healthcheck {
		t.Fatal("expected cfg.Healthcheck=true")
	}
	if got := healthcheckURL(":8080"); got != "http://127.0.0.1:8080/healthz" {
		t.Fatalf("healthcheckURL(:8080) = %q", got)
	}
	if got := healthcheckURL("0.0.0.0:9090"); got != "http://127.0.0.1:9090/healthz" {
		t.Fatalf("healthcheckURL(0.0.0.0:9090) = %q", got)
	}

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	}))
	defer okSrv.Close()
	okAddr := strings.TrimPrefix(okSrv.URL, "http://")
	if err := runHealthcheck(context.Background(), okAddr); err != nil {
		t.Fatalf("runHealthcheck healthy server: %v", err)
	}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()
	failAddr := strings.TrimPrefix(failSrv.URL, "http://")
	if err := runHealthcheck(context.Background(), failAddr); err == nil {
		t.Fatal("expected runHealthcheck to fail on 503")
	}
}

func TestServeRuntimeCancelsOnExitAndShutsDownBackend(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	wb := app.NewStoreBackend(context.Background(), nil, nil, nil, guard)
	webSrv, err := web.NewServer(wb, guard)
	if err != nil {
		t.Fatalf("web.NewServer: %v", err)
	}
	st := store.New(nil)
	queue := worker.NewPostgresQueue(st)
	wrk := worker.NewWorker(worker.Config{
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
	}, st, queue, nil, nil, nil, nil, guard, nil, nil, nil)
	rt := &daemonRuntime{
		wrk:         wrk,
		webBackend:  wb,
		webSrv:      webSrv,
		queue:       queue,
		scanRoots:   []string{musicRoot},
		stagingRoot: stagingRoot,
		stopSub:     func() {},
	}
	cfg := appConfig{
		HTTPAddr:    "127.0.0.1:0",
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveRuntime(ctx, cfg, st, rt, func(addr string) { ready <- addr })
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("timed out waiting for serveRuntime to listen")
	}
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serveRuntime: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for serveRuntime to exit")
	}
	if err := wb.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

type spyMonitorQueue struct {
	worker.JobQueue
	enqueued []struct {
		keyVal string
		runAt  time.Time
	}
}

func (s *spyMonitorQueue) EnqueueIdempotent(_ context.Context, _ string, _ any, _ string, keyVal string, runAt time.Time) (int64, error) {
	s.enqueued = append(s.enqueued, struct {
		keyVal string
		runAt  time.Time
	}{keyVal: keyVal, runAt: runAt})
	return int64(len(s.enqueued)), nil
}

type monitorArtistsDriver struct {
	now time.Time
}

func (d *monitorArtistsDriver) Open(string) (driver.Conn, error) {
	return &monitorArtistsConn{now: d.now}, nil
}

func (d *monitorArtistsDriver) Connect(context.Context) (driver.Conn, error) {
	return &monitorArtistsConn{now: d.now}, nil
}

func (d *monitorArtistsDriver) Driver() driver.Driver { return d }

type monitorArtistsConn struct {
	now time.Time
}

func (c *monitorArtistsConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *monitorArtistsConn) Close() error                        { return nil }
func (c *monitorArtistsConn) Begin() (driver.Tx, error)           { return nil, nil }
func (c *monitorArtistsConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM artists") {
		return &monitorArtistsRows{
			rows: [][]driver.Value{
				{"11111111-1111-4111-8111-111111111111", "NeverChecked", true, nil, "2020-01-01"},
				{"22222222-2222-4222-8222-222222222222", "RecentNotDue", true, c.now.Add(-2 * time.Hour), "2026-01-01"},
				{"33333333-3333-4333-8333-333333333333", "ActiveDue", true, c.now.Add(-25 * time.Hour), "2026-01-01"},
			},
		}, nil
	}
	return &daemonStubRows{}, nil
}

type monitorArtistsRows struct {
	rows [][]driver.Value
	idx  int
}

func (r *monitorArtistsRows) Columns() []string {
	return []string{"mbid", "name", "monitored", "last_checked_at", "last_release_date"}
}
func (r *monitorArtistsRows) Close() error { return nil }
func (r *monitorArtistsRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestEnqueueDueMonitoredArtistsCadenceStaggerAndSleepGate(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := sql.OpenDB(&monitorArtistsDriver{now: now})
	defer db.Close()
	st := store.New(db)

	q := &spyMonitorQueue{}
	// Sleep-gated -> 0 enqueues.
	enqueueDueMonitoredArtists(context.Background(), st, q, func(time.Time) bool { return false }, now)
	if len(q.enqueued) != 0 {
		t.Fatalf("expected 0 enqueues when sleep-gated, got %d", len(q.enqueued))
	}

	// Awake -> only NeverChecked and ActiveDue are enqueued, staggered 15s apart.
	enqueueDueMonitoredArtists(context.Background(), st, q, func(time.Time) bool { return true }, now)
	if len(q.enqueued) != 2 {
		t.Fatalf("expected 2 due artists, got %d (%+v)", len(q.enqueued), q.enqueued)
	}
	if q.enqueued[0].keyVal != "11111111-1111-4111-8111-111111111111" || q.enqueued[1].keyVal != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("unexpected enqueued artists: %+v", q.enqueued)
	}
	if !q.enqueued[0].runAt.Equal(now) || !q.enqueued[1].runAt.Equal(now.Add(15*time.Second)) {
		t.Fatalf("expected 15s stagger, got %v and %v", q.enqueued[0].runAt, q.enqueued[1].runAt)
	}
}
