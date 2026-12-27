package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type cancelAwareSlskd struct {
	mu           sync.Mutex
	remoteFile   string
	stagedFile   string
	enqueued     chan struct{}
	releaseWait  chan struct{}
	lateComplete bool
	deletedIDs   []string
	deletedUsers []string
}

func (s *cancelAwareSlskd) SearchAndPoll(_ context.Context, _ string, _ slskd.SearchOptions) (slskd.Search, error) {
	return slskd.Search{
		IsComplete: true,
		Responses: []slskd.SearchResponse{{
			Username:          "peer-cancel",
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

func (s *cancelAwareSlskd) EnqueueBatch(_ context.Context, user string, files []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	select {
	case s.enqueued <- struct{}{}:
	default:
	}
	return slskd.EnqueueResult{
		Username:   user,
		TransferID: "tr-cancel-1",
		Transfers:  []slskd.Transfer{{ID: "tr-cancel-1", Username: user, Filename: files[0].Filename}},
	}, nil
}

func (s *cancelAwareSlskd) WaitForTransfers(ctx context.Context, user string, ids []string) ([]slskd.Transfer, error) {
	if s.lateComplete {
		<-s.releaseWait
		return []slskd.Transfer{{ID: ids[0], Username: user, State: "Completed, Succeeded"}}, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.releaseWait:
		return []slskd.Transfer{{ID: ids[0], Username: user, State: "Completed, Succeeded"}}, nil
	}
}

func (s *cancelAwareSlskd) DeleteTransfer(_ context.Context, user, id string, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletedUsers = append(s.deletedUsers, user)
	s.deletedIDs = append(s.deletedIDs, id)
	return nil
}

func (s *cancelAwareSlskd) TranslatePath(_ string) (string, error) {
	return s.stagedFile, nil
}

func assertMusicRootEmpty(t *testing.T, musicRoot string) {
	t.Helper()
	err := filepath.WalkDir(musicRoot, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			t.Fatalf("unexpected promoted file in MUSIC_ROOT after cancel: %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk MUSIC_ROOT: %v", err)
	}
}

func TestCancelWantedMidTransferCleansUpAndBlocksPromotion(t *testing.T) {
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

	fakeSl := &cancelAwareSlskd{
		remoteFile:  `@@peer-cancel\Artist\Album\01 - Track.flac`,
		stagedFile:  staged,
		enqueued:    make(chan struct{}, 1),
		releaseWait: make(chan struct{}),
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
		MBID:         "11111111-1111-1111-1111-111111111111",
		ArtistCredit: "Artist",
		Title:        "Album",
		Tracks:       []domain.TrackManifest{{Position: 1, DiscNumber: 1, Title: "Track", DurationMS: 180000}},
	}}
	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, nil, mb, fakeSl, nil, tgr, guard, nil, nil, nil)

	payload, _ := json.Marshal(ReleaseAcquirePayload{
		WantedID:    42,
		ReleaseMBID: "11111111-1111-1111-1111-111111111111",
		ArtistName:  "Artist",
		Title:       "Album",
	})
	done := make(chan error, 1)
	go func() {
		done <- w.Dispatch(context.Background(), &Job{ID: 7, Kind: JobKindReleaseAcquire, Payload: payload})
	}()

	select {
	case <-fakeSl.enqueued:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slskd enqueue")
	}
	// Give TrackTransfers a brief moment to register transfer ID.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if w.CancelWanted(context.Background(), 42) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error from canceled job")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canceled job to exit")
	}

	fakeSl.mu.Lock()
	deleted := len(fakeSl.deletedIDs)
	fakeSl.mu.Unlock()
	if deleted == 0 {
		t.Fatal("expected DeleteTransfer to be called on CancelWanted")
	}
	assertMusicRootEmpty(t, musicRoot)
}

func TestLateCompletionAfterCancelNeverPromotesToMusicRoot(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stagingRoot, "01 - LateTrack.flac")
	if err := os.WriteFile(staged, []byte("fake-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeSl := &cancelAwareSlskd{
		remoteFile:   `@@peer-cancel\Artist\Album\01 - LateTrack.flac`,
		stagedFile:   staged,
		enqueued:     make(chan struct{}, 1),
		releaseWait:  make(chan struct{}),
		lateComplete: true,
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tgr := tagger.New(guard, &memTagBackend{tags: map[string]tagger.AudioTags{
		staged: {
			Title:       "LateTrack",
			Artist:      "Artist",
			Album:       "Album",
			TrackNumber: 1,
			DurationMS:  180000,
			BitrateKbps: 1000,
		},
	}})
	mb := &fakeMBClient{release: domain.Release{
		MBID:         "22222222-2222-2222-2222-222222222222",
		ArtistCredit: "Artist",
		Title:        "Album",
		Tracks:       []domain.TrackManifest{{Position: 1, DiscNumber: 1, Title: "LateTrack", DurationMS: 180000}},
	}}
	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, nil, mb, fakeSl, nil, tgr, guard, nil, nil, nil)

	payload, _ := json.Marshal(ReleaseAcquirePayload{
		WantedID:    99,
		ReleaseMBID: "22222222-2222-2222-2222-222222222222",
		ArtistName:  "Artist",
		Title:       "Album",
	})
	done := make(chan error, 1)
	go func() {
		done <- w.Dispatch(context.Background(), &Job{ID: 8, Kind: JobKindReleaseAcquire, Payload: payload})
	}()

	select {
	case <-fakeSl.enqueued:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slskd enqueue")
	}

	// Cancel first, then let WaitForTransfers return nil (simulating a race where transfer finished just as cancel fired).
	if !w.CancelWanted(context.Background(), 99) {
		t.Fatal("expected CancelWanted(99) to match active job")
	}
	close(fakeSl.releaseWait)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for late-completing job to exit")
	}
	assertMusicRootEmpty(t, musicRoot)
}

func TestActiveDownloadRegistryExpiredTombstone(t *testing.T) {
	reg := NewActiveDownloadRegistry()
	reg.mu.Lock()
	reg.canceledWanted[55] = time.Now().Add(-time.Second)
	reg.mu.Unlock()

	if reg.IsCanceled(55, 0) {
		t.Fatal("expected expired tombstone to return IsCanceled=false")
	}
	reg.mu.Lock()
	_, stillPresent := reg.canceledWanted[55]
	reg.mu.Unlock()
	if stillPresent {
		t.Fatal("expected expired tombstone to be deleted on IsCanceled")
	}

	reg.mu.Lock()
	reg.canceledWanted[56] = time.Now().Add(-time.Second)
	reg.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	unreg := reg.Register(56, 100, cancel)
	defer unreg()
	if ctx.Err() != nil {
		t.Fatal("expected Register not to cancel ctx for expired tombstone")
	}
	reg.mu.Lock()
	_, stillPresent56 := reg.canceledWanted[56]
	reg.mu.Unlock()
	if stillPresent56 {
		t.Fatal("expected expired tombstone 56 to be deleted on Register")
	}
}
