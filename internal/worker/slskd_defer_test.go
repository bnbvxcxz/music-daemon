package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type spyMBReleaseClient struct {
	errMBClient
	getReleaseCalls int
}

func (s *spyMBReleaseClient) GetRelease(context.Context, string) (domain.Release, error) {
	s.getReleaseCalls++
	return domain.Release{}, errors.New("should not call MusicBrainz while slskd is unavailable")
}

func TestReleaseAcquireDefersWhenSlskdConnectingWithoutCallingMB(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	payload, _ := json.Marshal(ReleaseAcquirePayload{
		WantedID:    42,
		ReleaseMBID: "11111111-1111-4111-8111-111111111111",
		ArtistName:  "Test Artist",
		Title:       "Test Album",
	})
	q := &deferSpyQueue{
		jobs: []*Job{
			{ID: 1, Kind: JobKindReleaseAcquire, Payload: payload, Attempts: 1, MaxAttempts: 5},
		},
	}
	mbSpy := &spyMBReleaseClient{}
	fakeSlskd := &fakeProbeSlskd{
		st: slskd.ApplicationStatus{ServerState: "Connecting", IsConnected: false, IsLoggedIn: false, Version: "0.22.3"},
	}
	reg := domain.NewServiceHealthRegistry()
	reg.SetSlskd(domain.SlskdHealthSnapshot{
		Configured: true,
		Reachable:  true,
		Connecting: true,
		Detail:     "Connecting",
	})

	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	wrk := NewWorker(
		Config{MusicRoot: musicDir, StagingRoot: stagingDir, MinFreeDiskBytes: -1},
		nil,
		q,
		mbSpy,
		fakeSlskd,
		nil,
		tagger.New(guard, nil),
		guard,
		nil,
		nil,
		nil,
	)
	wrk.SetHealthRegistry(reg)

	worked, err := wrk.RunOnce(context.Background())
	if !worked || err == nil {
		t.Fatalf("expected worked=true and deferral error, got worked=%v err=%v", worked, err)
	}
	if q.deferCalls != 1 || q.failCalls != 0 {
		t.Fatalf("expected deferCalls=1 failCalls=0, got defer=%d fail=%d", q.deferCalls, q.failCalls)
	}
	if mbSpy.getReleaseCalls != 0 {
		t.Fatalf("expected 0 MusicBrainz GetRelease calls while slskd connecting, got %d", mbSpy.getReleaseCalls)
	}

	// Once slskd probe reports Connected + LoggedIn, health recovers automatically.
	fakeSlskd.st = slskd.ApplicationStatus{ServerState: "Connected, LoggedIn", IsConnected: true, IsLoggedIn: true, Version: "0.22.3"}
	wrk.ProbeServicesNow(context.Background())
	snap := reg.Slskd()
	if !snap.Reachable || snap.Connecting || snap.Disconnected {
		t.Fatalf("expected recovered slskd snapshot, got %+v", snap)
	}
}

type recordingCleanupSlskd struct {
	fakeSlskdClient
	waitErr        error
	deleteCalled   int
	deleteCtxAlive bool
}

func (s *recordingCleanupSlskd) EnqueueBatch(context.Context, string, []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	return slskd.EnqueueResult{Transfers: []slskd.Transfer{{ID: "tr-1"}}}, nil
}

func (s *recordingCleanupSlskd) WaitForTransfers(context.Context, string, []string) ([]slskd.Transfer, error) {
	return nil, s.waitErr
}

func (s *recordingCleanupSlskd) DeleteTransfer(ctx context.Context, _ string, _ string, _ bool) error {
	s.deleteCalled++
	s.deleteCtxAlive = ctx.Err() == nil
	return nil
}

func TestDownloadSlskdRecordingCandidateTransientAndCancelCleanup(t *testing.T) {
	w := &Worker{}

	// 1. Canceled context must still run DeleteTransfer with a live context and not blacklist peer.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cli1 := &recordingCleanupSlskd{waitErr: context.Canceled}
	var failed1 []string
	_, _, ok := w.downloadSlskdRecordingCandidate(ctx, 1, cli1, "peer-a", slskd.SearchFile{Filename: "a.flac", Size: 100}, &failed1)
	if ok {
		t.Fatal("expected ok=false on canceled transfer")
	}
	if cli1.deleteCalled != 1 || !cli1.deleteCtxAlive {
		t.Fatalf("expected DeleteTransfer once with live ctx, got called=%d alive=%v", cli1.deleteCalled, cli1.deleteCtxAlive)
	}
	if len(failed1) != 0 {
		t.Fatalf("expected no failedPeers on cancel, got %v", failed1)
	}

	// 2. Transient slskd error must not blacklist peer.
	cli2 := &recordingCleanupSlskd{waitErr: slskd.ErrTransientOutage}
	var failed2 []string
	_, _, ok = w.downloadSlskdRecordingCandidate(context.Background(), 2, cli2, "peer-b", slskd.SearchFile{Filename: "b.flac", Size: 100}, &failed2)
	if ok || cli2.deleteCalled != 1 || len(failed2) != 0 {
		t.Fatalf("transient error: ok=%v deleteCalled=%d failedPeers=%v", ok, cli2.deleteCalled, failed2)
	}
}

type mbPausedRecordingClient struct {
	errMBClient
}

func (mbPausedRecordingClient) GetRecording(context.Context, string) (domain.TrackManifest, error) {
	return domain.TrackManifest{}, mb.ErrUpstreamPaused
}

func TestHandleRecordingAcquireMBBreakerDoesNotMarkWantedFailed(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var markedFailed bool
	state := &workerStubState{
		onExec: func(query string, args []driver.NamedValue) (sql.Result, error) {
			if strings.Contains(query, "UPDATE wanted") && len(args) > 0 && args[0].Value == string(domain.WantedStatusFailed) {
				markedFailed = true
			}
			return driver.RowsAffected(1), nil
		},
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	w := NewWorker(
		Config{MusicRoot: musicDir, StagingRoot: stagingDir, MinFreeDiskBytes: -1},
		openWorkerStubStore(t, state),
		nil,
		mbPausedRecordingClient{},
		&fakeSlskdClient{},
		nil,
		tagger.New(guard, nil),
		guard,
		nil,
		nil,
		nil,
	)
	err := w.handleRecordingAcquire(context.Background(), RecordingAcquirePayload{
		WantedID:      42,
		RecordingMBID: "11111111-1111-4111-8111-111111111111",
	})
	if !errors.Is(err, mb.ErrUpstreamPaused) {
		t.Fatalf("expected ErrUpstreamPaused, got %v", err)
	}
	if markedFailed {
		t.Fatal("handleRecordingAcquire must not mark wanted item failed on MB breaker error")
	}
}
