package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type leaseChaosSlskd struct {
	mu           sync.Mutex
	remoteFile   string
	stagedFile   string
	enqueueCount atomic.Int32
	firstStarted chan struct{}
	releaseFirst chan struct{}
	deletedIDs   []string
}

func (s *leaseChaosSlskd) SearchAndPoll(_ context.Context, _ string, _ slskd.SearchOptions) (slskd.Search, error) {
	return slskd.Search{
		IsComplete: true,
		Responses: []slskd.SearchResponse{{
			Username:          "peer-lease",
			HasFreeUploadSlot: true,
			Files: []slskd.SearchFile{{
				Filename: s.remoteFile,
				Size:     15000000,
				BitRate:  1000,
				Length:   180,
			}},
		}},
	}, nil
}

func (s *leaseChaosSlskd) EnqueueBatch(_ context.Context, user string, files []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	n := s.enqueueCount.Add(1)
	if n == 1 {
		select {
		case s.firstStarted <- struct{}{}:
		default:
		}
	}
	id := "tr-lease-1"
	if n > 1 {
		id = "tr-lease-2"
	}
	return slskd.EnqueueResult{
		Username:   user,
		TransferID: id,
		Transfers:  []slskd.Transfer{{ID: id, Username: user, Filename: files[0].Filename}},
	}, nil
}

func (s *leaseChaosSlskd) WaitForTransfers(ctx context.Context, user string, ids []string) ([]slskd.Transfer, error) {
	if ids[0] == "tr-lease-1" {
		// Simulate first worker stalling until its lease/context is canceled.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.releaseFirst:
			return []slskd.Transfer{{ID: ids[0], Username: user, State: "Completed, Succeeded"}}, nil
		}
	}
	// Restarted worker's re-claimed transfer completes cleanly.
	return []slskd.Transfer{{ID: ids[0], Username: user, State: "Completed, Succeeded"}}, nil
}

func (s *leaseChaosSlskd) DeleteTransfer(_ context.Context, _ string, id string, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletedIDs = append(s.deletedIDs, id)
	return nil
}

func (s *leaseChaosSlskd) TranslatePath(_ string) (string, error) {
	return s.stagedFile, nil
}

func TestWorkerRestartExpiredLeaseDoesNotOrphanOrDoublePromote(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stagingRoot, "01 - Track.flac")
	if err := os.WriteFile(staged, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	chaos := &leaseChaosSlskd{
		remoteFile:   `@@peer-lease\Artist\Album\01 - Track.flac`,
		stagedFile:   staged,
		firstStarted: make(chan struct{}, 1),
		releaseFirst: make(chan struct{}),
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tgr := tagger.New(guard, &memTagBackend{tags: map[string]tagger.AudioTags{
		staged: {
			Title:       "Track",
			Artist:      "Artist",
			Album:       "Album",
			TrackNumber: 1,
			DurationMS:  180000,
			BitrateKbps: 1000,
		},
	}})
	mb := &fakeMBClient{release: domain.Release{
		MBID:         "33333333-3333-3333-3333-333333333333",
		ArtistCredit: "Artist",
		Title:        "Album",
		Tracks:       []domain.TrackManifest{{Position: 1, DiscNumber: 1, Title: "Track", DurationMS: 180000}},
	}}
	memQ := &memJobQueue{}
	if _, err := memQ.Enqueue(context.Background(), JobKindReleaseAcquire, ReleaseAcquirePayload{
		WantedID:    101,
		ReleaseMBID: mb.release.MBID,
		ArtistName:  "Artist",
		Title:       "Album",
	}, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Worker 1 claims job and stalls; simulate lease expiry / shutdown via context cancellation.
	w1 := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, memQ, mb, chaos, nil, tgr, guard, nil, nil, nil)
	leaseCtx, leaseCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := w1.RunOnce(leaseCtx)
		errCh <- err
	}()

	select {
	case <-chaos.firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker 1 enqueue")
	}
	leaseCancel()
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker 1 to exit on lease/context cancel")
	}

	// Worker 2 ("restart") re-claims the failed/expired job and completes promotion.
	memQ.mu.Lock()
	memQ.jobs[0].Status = domain.JobStatusPending
	memQ.jobs[0].RunAt = time.Now().Add(-time.Second)
	memQ.mu.Unlock()
	w2 := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, memQ, mb, chaos, nil, tgr, guard, nil, nil, nil)
	worked, err := w2.RunOnce(context.Background())
	if !worked || err != nil {
		t.Fatalf("worker 2 RunOnce: worked=%v err=%v", worked, err)
	}

	// Verify tr-lease-1 was cleaned up (not orphaned) and MUSIC_ROOT has exactly 1 promoted file (no double-promotion).
	chaos.mu.Lock()
	deleted := append([]string(nil), chaos.deletedIDs...)
	chaos.mu.Unlock()
	if len(deleted) == 0 || deleted[0] != "tr-lease-1" {
		t.Fatalf("expected orphaned transfer tr-lease-1 to be deleted, got %v", deleted)
	}

	var files []string
	if walkErr := filepath.WalkDir(musicRoot, func(path string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	}); walkErr != nil {
		t.Fatal(walkErr)
	}
	if len(files) != 1 {
		t.Fatalf("expected exactly 1 promoted file in MUSIC_ROOT, got %d: %v", len(files), files)
	}
}

type lostLeaseQueue struct {
	stubCadenceQueue
}

func (*lostLeaseQueue) ExtendLease(context.Context, int64, time.Duration) error {
	return store.ErrNotFound
}

func TestStartLeaseHeartbeatCancelsJobContextOnLostLease(t *testing.T) {
	w := &Worker{
		cfg:   Config{LeaseDuration: 150 * time.Millisecond},
		queue: &lostLeaseQueue{},
	}
	jobCtx, stop := w.startLeaseHeartbeat(context.Background(), 99)
	defer stop()

	select {
	case <-jobCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("expected jobCtx to cancel when ExtendLease returns ErrNotFound")
	}

	// Verify clearDeferCount removes tracked entry.
	_ = w.deferLimitExceeded(99, time.Now())
	w.clearDeferCount(99)
	w.deferMu.Lock()
	_, exists := w.deferCounts[99]
	w.deferMu.Unlock()
	if exists {
		t.Fatal("expected clearDeferCount to remove job 99")
	}
}
