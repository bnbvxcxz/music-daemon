package worker

import (
	"context"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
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
}
