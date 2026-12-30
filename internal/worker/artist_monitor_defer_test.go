package worker

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type deferSpyQueue struct {
	jobs       []*Job
	deferCalls int
	failCalls  int
	lastRunAt  time.Time
}

func (q *deferSpyQueue) Enqueue(context.Context, string, any, time.Time) (int64, error) {
	return 1, nil
}

func (q *deferSpyQueue) EnqueueIdempotent(context.Context, string, any, string, string, time.Time) (int64, error) {
	return 1, nil
}

func (q *deferSpyQueue) ClaimNext(context.Context, time.Duration) (*Job, error) {
	if len(q.jobs) == 0 {
		return nil, nil
	}
	j := q.jobs[0]
	q.jobs = q.jobs[1:]
	return j, nil
}

func (q *deferSpyQueue) Complete(context.Context, int64) error { return nil }

func (q *deferSpyQueue) Fail(context.Context, int64, error) error {
	q.failCalls++
	return nil
}

func (q *deferSpyQueue) Defer(_ context.Context, _ int64, runAt time.Time, _ string) error {
	q.deferCalls++
	q.lastRunAt = runAt
	return nil
}

func (q *deferSpyQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *deferSpyQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *deferSpyQueue) SetQueuePaused(context.Context, bool) error        { return nil }

type errMBClient struct{ err error }

func (e errMBClient) GetRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, e.err
}

func (e errMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, e.err
}

func (e errMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	return nil, e.err
}

func TestArtistMonitorDefersOnOpenBreaker(t *testing.T) {
	payload := []byte(`{"artist_mbid":"11111111-1111-4111-8111-111111111111","artist_name":"Test"}`)
	until := time.Now().UTC().Add(45 * time.Second)
	q := &deferSpyQueue{
		jobs: []*Job{
			{ID: 1, Kind: JobKindArtistMonitor, Attempts: 1, MaxAttempts: 3, Payload: payload},
			{ID: 2, Kind: JobKindArtistMonitor, Attempts: 1, MaxAttempts: 3, Payload: payload},
		},
	}

	guard := tagger.NewPathGuard([]string{t.TempDir(), t.TempDir()}, nil)
	w1 := NewWorker(Config{}, nil, q, errMBClient{err: mb.ErrUpstreamPaused}, nil, nil, nil, guard, nil, nil, nil)
	if worked, _ := w1.RunOnce(context.Background()); !worked {
		t.Fatal("expected job 1 to run")
	}

	w2 := NewWorker(Config{}, nil, q, errMBClient{err: &httpclient.CircuitOpenError{Host: "musicbrainz.org", Until: until}}, nil, nil, nil, guard, nil, nil, nil)
	if worked, _ := w2.RunOnce(context.Background()); !worked {
		t.Fatal("expected job 2 to run")
	}

	if q.deferCalls != 2 || q.failCalls != 0 {
		t.Fatalf("expected deferCalls=2 failCalls=0, got defer=%d fail=%d", q.deferCalls, q.failCalls)
	}
	if q.lastRunAt.Before(until) {
		t.Fatalf("expected run_at (%s) past circuit open until (%s)", q.lastRunAt, until)
	}

	// release_acquire and artist_sync also defer on open MusicBrainz breaker.
	q2 := &deferSpyQueue{}
	w3 := NewWorker(Config{}, nil, q2, errMBClient{err: mb.ErrUpstreamPaused}, nil, nil, nil, guard, nil, nil, nil)
	w3.handleDispatchError(context.Background(), &Job{ID: 3, Kind: JobKindReleaseAcquire, Attempts: 1, MaxAttempts: 3}, time.Millisecond, mb.ErrUpstreamPaused)
	w3.handleDispatchError(context.Background(), &Job{ID: 4, Kind: JobKindArtistSync, Attempts: 1, MaxAttempts: 3}, time.Millisecond, mb.ErrUpstreamPaused)
	if q2.deferCalls != 2 || q2.failCalls != 0 {
		t.Fatalf("expected release_acquire & artist_sync deferCalls=2 failCalls=0, got defer=%d fail=%d", q2.deferCalls, q2.failCalls)
	}

	// Once MB cooldown is recorded on a worker, RunOnce skips ClaimNext until cooldown closes (no claim/defer storm).
	qStorm := &deferSpyQueue{
		jobs: []*Job{
			{ID: 10, Kind: JobKindArtistMonitor, Attempts: 1, MaxAttempts: 3, Payload: payload},
			{ID: 11, Kind: JobKindArtistMonitor, Attempts: 1, MaxAttempts: 3, Payload: payload},
			{ID: 12, Kind: JobKindArtistMonitor, Attempts: 1, MaxAttempts: 3, Payload: payload},
		},
	}
	wStorm := NewWorker(Config{}, nil, qStorm, errMBClient{err: mb.ErrUpstreamPaused}, nil, nil, nil, guard, nil, nil, nil)
	if worked, _ := wStorm.RunOnce(context.Background()); !worked {
		t.Fatal("expected initial job to run and trip cooldown")
	}
	if worked, err := wStorm.RunOnce(context.Background()); worked || err != nil {
		t.Fatalf("expected second RunOnce during MB cooldown to back off (worked=false, err=nil), got worked=%v err=%v", worked, err)
	}
	if len(qStorm.jobs) != 2 {
		t.Fatalf("expected remaining 2 jobs to stay unclaimed during cooldown, got %d remaining", len(qStorm.jobs))
	}

	// logBreakerDeferral must log the actual job kind rather than hardcoding artist_monitor.
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)
	wLog := NewWorker(Config{}, nil, q2, errMBClient{err: mb.ErrUpstreamPaused}, nil, nil, nil, guard, nil, nil, nil)
	wLog.logBreakerDeferral(99, JobKindReleaseAcquire, time.Now().UTC().Add(30*time.Second), mb.ErrUpstreamPaused)
	if !strings.Contains(logBuf.String(), "release_acquire deferred until") {
		t.Fatalf("expected log to mention release_acquire, got %q", logBuf.String())
	}
}

type ruleCountConnector struct{ d *ruleCountDriver }

func (c *ruleCountConnector) Connect(context.Context) (driver.Conn, error) {
	return &ruleCountConn{d: c.d}, nil
}
func (c *ruleCountConnector) Driver() driver.Driver { return c.d }

type ruleCountDriver struct {
	ruleQueries int
}

func (d *ruleCountDriver) Open(string) (driver.Conn, error) { return &ruleCountConn{d: d}, nil }

type ruleCountConn struct{ d *ruleCountDriver }

func (c *ruleCountConn) Prepare(string) (driver.Stmt, error) { return nil, io.EOF }
func (c *ruleCountConn) Close() error                        { return nil }
func (c *ruleCountConn) Begin() (driver.Tx, error)           { return &pagedMissingTx{}, nil }

func (c *ruleCountConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (c *ruleCountConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM artist_monitoring_rules amr") {
		c.d.ruleQueries++
	}
	return &pagedRows{cols: []string{"ok"}}, nil
}

func TestHandleArtistMonitorLooksUpRuleOnce(t *testing.T) {
	const artistMBID = "11111111-1111-4111-8111-111111111111"
	drv := &ruleCountDriver{}
	db := sql.OpenDB(&ruleCountConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })

	mbCli := &countingCacheMBClient{
		artistRGs: []domain.ReleaseGroup{
			{MBID: "22222222-2222-4222-8222-222222222221", ArtistMBID: artistMBID, Title: "Single 1", PrimaryType: "Single"},
			{MBID: "22222222-2222-4222-8222-222222222222", ArtistMBID: artistMBID, Title: "Single 2", PrimaryType: "Single"},
			{MBID: "22222222-2222-4222-8222-222222222223", ArtistMBID: artistMBID, Title: "Single 3", PrimaryType: "Single"},
			{MBID: "22222222-2222-4222-8222-222222222224", ArtistMBID: artistMBID, Title: "Single 4", PrimaryType: "Single"},
		},
	}
	guard := tagger.NewPathGuard([]string{t.TempDir(), t.TempDir()}, nil)
	w := NewWorker(Config{}, store.New(db), &deferSpyQueue{}, mbCli, nil, nil, nil, guard, nil, nil, nil)

	if err := w.handleArtistMonitor(context.Background(), ArtistMonitorPayload{
		ArtistMBID: artistMBID,
		ArtistName: "Test Artist",
	}); err != nil {
		t.Fatalf("handleArtistMonitor error: %v", err)
	}
	if drv.ruleQueries != 1 {
		t.Fatalf("expected monitoring rule to be queried once for 4 release groups, got %d", drv.ruleQueries)
	}
}
