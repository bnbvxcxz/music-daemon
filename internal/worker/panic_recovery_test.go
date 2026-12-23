package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type panicTestQueue struct {
	mu        sync.Mutex
	jobs      []*Job
	failed    map[int64]error
	completed map[int64]bool
}

func (q *panicTestQueue) Enqueue(context.Context, string, any, time.Time) (int64, error) {
	return 0, nil
}

func (q *panicTestQueue) EnqueueIdempotent(context.Context, string, any, string, string, time.Time) (int64, error) {
	return 0, nil
}

func (q *panicTestQueue) ClaimNext(context.Context, time.Duration) (*Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.jobs) == 0 {
		return nil, nil
	}
	j := q.jobs[0]
	q.jobs = q.jobs[1:]
	return j, nil
}

func (q *panicTestQueue) Complete(_ context.Context, jobID int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.completed == nil {
		q.completed = make(map[int64]bool)
	}
	q.completed[jobID] = true
	return nil
}

func (q *panicTestQueue) Fail(_ context.Context, jobID int64, jobErr error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed == nil {
		q.failed = make(map[int64]error)
	}
	q.failed[jobID] = jobErr
	return nil
}

func (q *panicTestQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *panicTestQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *panicTestQueue) SetQueuePaused(context.Context, bool) error        { return nil }

type panicMBClient struct{}

func (m *panicMBClient) GetRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (m *panicMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (m *panicMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	panic("simulated mb panic")
}

func TestWorkerRunOnceRecoversPanicAndContinues(t *testing.T) {
	// Enqueue a job with a nil MB client that panics when artist_monitor runs,
	// followed by a harmless job (unknown kind returns error without panicking, or library_scan with empty root).
	q := &panicTestQueue{
		jobs: []*Job{
			{
				ID:          101,
				Kind:        JobKindArtistMonitor,
				Payload:     json.RawMessage(`{"artist_mbid":"11111111-1111-4111-8111-111111111111","artist_name":"Panic Artist"}`),
				Attempts:    1,
				MaxAttempts: 3,
			},
			{
				ID:          102,
				Kind:        "unknown_test_kind",
				Payload:     json.RawMessage(`{}`),
				Attempts:    1,
				MaxAttempts: 3,
			},
		},
	}

	// nil store + nil mb client: artist_monitor will panic inside handleArtistSync/handleArtistMonitor
	// when dereferencing w.mb or w.st, testing dispatchSafe recovery.
	// Wait: let's force a guaranteed panic via a nil MusicBrainzClient on artist_monitor with a non-nil store?
	// Even simpler: NewWorker with nil store panics on w.st.HasDB() or similar.
	tmp := t.TempDir()
	w := &Worker{
		queue: q,
		mb:    &panicMBClient{},
		cfg: Config{
			MusicRoot:     tmp,
			StagingRoot:   tmp,
			LeaseDuration: 30 * time.Second,
		},
	}

	worked, err := w.RunOnce(context.Background())
	if !worked {
		t.Fatalf("expected worked=true for panicked job")
	}
	if err == nil || !strings.Contains(err.Error(), "worker panic") {
		t.Fatalf("expected worker panic error, got %v", err)
	}
	if q.failed[101] == nil || !strings.Contains(q.failed[101].Error(), "worker panic") {
		t.Fatalf("expected job 101 marked failed with panic error, got %v", q.failed[101])
	}
	if q.completed[101] {
		t.Fatalf("panicked job 101 must not be marked completed")
	}

	// Subsequent job still runs cleanly.
	worked2, err2 := w.RunOnce(context.Background())
	if !worked2 {
		t.Fatalf("expected second job to run")
	}
	if err2 == nil || errors.Is(err2, context.Canceled) {
		t.Fatalf("expected unknown kind error on job 102, got %v", err2)
	}
	if q.failed[102] == nil {
		t.Fatalf("expected job 102 to be marked failed")
	}
}
