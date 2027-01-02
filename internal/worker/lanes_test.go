package worker

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type laneTestQueue struct {
	mu      sync.Mutex
	jobs    []*Job
	doneIDs []int64
}

func (q *laneTestQueue) Enqueue(context.Context, string, any, time.Time) (int64, error) {
	return 0, nil
}

func (q *laneTestQueue) EnqueueIdempotent(context.Context, string, any, string, string, time.Time) (int64, error) {
	return 0, nil
}

func (q *laneTestQueue) ClaimNext(ctx context.Context, d time.Duration) (*Job, error) {
	return q.ClaimNextByKinds(ctx, d, nil)
}

func (q *laneTestQueue) ClaimNextByKinds(_ context.Context, _ time.Duration, kinds []string) (*Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, j := range q.jobs {
		if len(kinds) == 0 || slices.Contains(kinds, j.Kind) {
			q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
			return j, nil
		}
	}
	return nil, nil
}

func (q *laneTestQueue) Complete(_ context.Context, jobID int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.doneIDs = append(q.doneIDs, jobID)
	return nil
}
func (q *laneTestQueue) Fail(context.Context, int64, error) error          { return nil }
func (q *laneTestQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *laneTestQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *laneTestQueue) SetQueuePaused(context.Context, bool) error        { return nil }

func TestWorkerMaintenanceRunsWhenMBBreakerOpen(t *testing.T) {
	q := &laneTestQueue{
		jobs: []*Job{
			{ID: 1, Kind: JobKindArtistMonitor, Payload: []byte(`{"artist_mbid":"11111111-1111-1111-1111-111111111111"}`)},
			{ID: 2, Kind: JobKindUpgradePass},
		},
	}
	w := NewWorker(Config{PollInterval: 5 * time.Millisecond}, nil, q, nil, nil, nil, nil, nil, nil, nil, nil)
	var upgradeRan atomic.Bool
	w.SetUpgradePassFn(func(context.Context) error {
		upgradeRan.Store(true)
		return nil
	})
	// Open MB breaker for 10 minutes.
	w.recordMBBreakerCooldown(time.Now().UTC().Add(10 * time.Minute))

	// RunOnce must skip MB-dependent artist_monitor and still claim/complete upgrade_pass.
	worked, err := w.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if !worked {
		t.Fatal("expected maintenance job to run while MB breaker is open")
	}
	if !upgradeRan.Load() {
		t.Fatal("expected upgrade_pass callback to execute")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.jobs) != 1 || q.jobs[0].ID != 1 {
		t.Fatalf("expected MB-dependent job 1 to remain pending, got %+v", q.jobs)
	}
	if len(q.doneIDs) != 1 || q.doneIDs[0] != 2 {
		t.Fatalf("expected doneIDs=[2], got %v", q.doneIDs)
	}
}

type blockingMBForLaneTest struct {
	MusicBrainzClient
	started chan struct{}
	release chan struct{}
}

func (b *blockingMBForLaneTest) GetRelease(context.Context, string) (domain.Release, error) {
	close(b.started)
	<-b.release
	return domain.Release{}, nil
}

func (b *blockingMBForLaneTest) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

type noopSlskdForLaneTest struct {
	SlskdClient
}

func (noopSlskdForLaneTest) SearchAndPoll(context.Context, string, slskd.SearchOptions) (slskd.Search, error) {
	return slskd.Search{}, nil
}

func TestWorkerMaintenanceNotBlockedBySlowAcquireLane(t *testing.T) {
	q := &laneTestQueue{
		jobs: []*Job{
			{ID: 10, Kind: JobKindReleaseAcquire, Payload: []byte(`{"release_mbid":"11111111-1111-1111-1111-111111111111"}`)},
		},
	}
	bmb := &blockingMBForLaneTest{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	w := NewWorker(Config{
		MusicRoot:        t.TempDir(),
		StagingRoot:      t.TempDir(),
		MinFreeDiskBytes: -1,
		PollInterval:     5 * time.Millisecond,
	}, nil, q, bmb, noopSlskdForLaneTest{}, nil, &tagger.Tagger{}, nil, nil, nil, nil)
	upgradeDone := make(chan struct{})
	w.SetUpgradePassFn(func(context.Context) error {
		close(upgradeDone)
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- w.Start(ctx)
	}()

	select {
	case <-bmb.started:
	case <-time.After(2 * time.Second):
		t.Fatal("acquisition lane did not start release_acquire")
	}
	// Enqueue maintenance job while acquisition lane is actively blocked.
	q.mu.Lock()
	q.jobs = append(q.jobs, &Job{ID: 11, Kind: JobKindUpgradePass})
	q.mu.Unlock()
	w.Wake()

	select {
	case <-upgradeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("maintenance lane did not execute upgrade_pass while acquisition lane was blocked")
	}
	close(bmb.release)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not shut down cleanly")
	}
}
