package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestParseLastFMResponseTable(t *testing.T) {
	cases := []struct {
		name    string
		data    []byte
		wantLen int
		wantErr bool
	}{
		{
			name:    "recenttracks json",
			data:    []byte(`{"recenttracks":{"track":[{"name":"Track A","mbid":"11111111-1111-4111-8111-111111111111","artist":{"#text":"Artist A"}}]}}`),
			wantLen: 1,
		},
		{
			name:    "toptracks json",
			data:    []byte(`{"toptracks":{"track":[{"name":"Track B","artist":{"name":"Artist B"}}]}}`),
			wantLen: 1,
		},
		{
			name:    "invalid json",
			data:    []byte(`{bad`),
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseLastFMResponse(tc.data)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("len = %d, want %d", len(got), tc.wantLen)
			}
		})
	}
}

func TestCheckExistingPromotionConflictTable(t *testing.T) {
	profile := judge.DefaultQualityProfile()
	cases := []struct {
		name         string
		dstExists    bool
		existingBps  int
		incomingTier judge.QualityTier
		forceReplace bool
		wantSkip     bool
		wantExisted  bool
	}{
		{
			name:         "no existing file proceeds",
			dstExists:    false,
			incomingTier: judge.TierMP3320,
			wantSkip:     false,
			wantExisted:  false,
		},
		{
			name:         "existing superior flac skips mp3-320",
			dstExists:    true,
			existingBps:  900,
			incomingTier: judge.TierMP3320,
			wantSkip:     true,
			wantExisted:  true,
		},
		{
			name:         "forceReplace overwrites existing superior file",
			dstExists:    true,
			existingBps:  900,
			incomingTier: judge.TierMP3320,
			forceReplace: true,
			wantSkip:     false,
			wantExisted:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "in.mp3")
			_ = os.WriteFile(src, []byte("in"), 0o644)
			dst := filepath.Join(dir, "out.flac")
			if tc.dstExists {
				_ = os.WriteFile(dst, []byte("out"), 0o644)
			}
			guard := tagger.NewPathGuard([]string{dir}, nil)
			tb := &memTagBackend{tags: map[string]tagger.AudioTags{
				dst: {BitrateKbps: tc.existingBps, BitDepth: 16, SampleRate: 44100},
			}}
			w := NewWorker(Config{MusicRoot: dir, StagingRoot: dir}, nil, nil, nil, nil, nil, tagger.New(guard, tb), guard, nil, nil, nil)
			inRank := judge.RankTier(tc.incomingTier, profile)
			_, existed, skip := w.checkExistingPromotionConflict(context.Background(), src, dst, domain.TrackManifest{}, tagger.AudioTags{}, tc.incomingTier, inRank, profile, tc.forceReplace, dir, map[string]bool{})
			if skip != tc.wantSkip || existed != tc.wantExisted {
				t.Fatalf("got (existed=%v, skip=%v), want (existed=%v, skip=%v)", existed, skip, tc.wantExisted, tc.wantSkip)
			}
		})
	}
}

func TestExecuteFileRestoreTable(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(dir string) FileRestorePayload
		wantErr bool
	}{
		{
			name: "missing target path errors",
			setup: func(_ string) FileRestorePayload {
				return FileRestorePayload{}
			},
			wantErr: true,
		},
		{
			name: "removes newly created file when ExistedBefore is false",
			setup: func(dir string) FileRestorePayload {
				p := filepath.Join(dir, "created.flac")
				_ = os.WriteFile(p, []byte("abc"), 0o644)
				h, _ := FileSHA256(p)
				return FileRestorePayload{TargetPath: p, ExistedBefore: false, ExpectedSHA256: h}
			},
		},
		{
			name: "conflict when ExistedBefore true and ExpectedSHA256 empty while target exists",
			setup: func(dir string) FileRestorePayload {
				p := filepath.Join(dir, "target.flac")
				b := filepath.Join(dir, "bak.flac")
				_ = os.WriteFile(p, []byte("new"), 0o644)
				_ = os.WriteFile(b, []byte("old"), 0o644)
				return FileRestorePayload{TargetPath: p, BackupPath: b, ExistedBefore: true}
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			guard := tagger.NewPathGuard([]string{dir}, nil)
			p := tc.setup(dir)
			err := executeFileRestore(context.Background(), p, guard)
			if tc.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestCueSplitRejectsTraversalAndQuarantineReturnsRemoveError(t *testing.T) {
	dir := t.TempDir()
	cuePath := filepath.Join(dir, "album.cue")
	cueBody := "FILE \"../../etc/passwd\" WAVE\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n"
	if err := os.WriteFile(cuePath, []byte(cueBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SplitCueImage(context.Background(), "nonexistent-ffmpeg", cuePath, filepath.Join(dir, "missing.flac"), filepath.Join(dir, "out")); err == nil {
		t.Fatal("expected SplitCueImage to fail without using escaped tr.File")
	}

	if _, err := QuarantineArtifact(filepath.Join(dir, "does-not-exist.flac"), ""); err != nil {
		t.Fatalf("QuarantineArtifact missing file = %v, want nil", err)
	}
	nonEmptyDir := filepath.Join(dir, "nonempty")
	_ = os.MkdirAll(nonEmptyDir, 0o755)
	_ = os.WriteFile(filepath.Join(nonEmptyDir, "child"), []byte("x"), 0o644)
	if _, err := QuarantineArtifact(nonEmptyDir, ""); err == nil {
		t.Fatal("expected QuarantineArtifact to return os.Remove error on non-empty directory")
	}

	if _, err := backupFileForRollback(filepath.Join(dir, "missing.flac"), dir); err == nil {
		t.Fatal("expected backupFileForRollback error for missing source")
	}
}

func TestCadenceDoesNotAdvanceOnEnqueueFailure(t *testing.T) {
	failErr := errors.New("db down")
	fq := &failingJobQueue{err: failErr}
	w := NewWorker(Config{}, nil, fq, nil, nil, nil, nil, nil, nil, nil, nil)
	sched := NewUsageScheduler(DefaultSleepConfig(), time.Now())
	w.SetScheduler(sched)

	old := time.Now().Add(-24 * time.Hour)
	st := cadenceTracker{
		lastScanAt:    old,
		lastMissingAt: old,
	}
	w.runPeriodicCadence(context.Background(), time.Now(), &st)
	if !st.lastScanAt.Equal(old) {
		t.Fatalf("lastScanAt advanced on enqueue failure: got %v, want %v", st.lastScanAt, old)
	}
}

type failingJobQueue struct{ err error }

func (f *failingJobQueue) Enqueue(context.Context, string, any, time.Time) (int64, error) {
	return 0, f.err
}

func (f *failingJobQueue) EnqueueIdempotent(context.Context, string, any, string, string, time.Time) (int64, error) {
	return 0, f.err
}

func (f *failingJobQueue) ClaimNext(context.Context, time.Duration) (*Job, error) {
	return nil, f.err
}

func (f *failingJobQueue) ExtendLease(context.Context, int64, time.Duration) error { return f.err }

func (f *failingJobQueue) Complete(context.Context, int64) error { return f.err }

func (f *failingJobQueue) Fail(context.Context, int64, error) error { return f.err }

func (f *failingJobQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, f.err }

func (f *failingJobQueue) IsQueuePaused(context.Context) (bool, error) { return false, nil }

func (f *failingJobQueue) SetQueuePaused(context.Context, bool) error { return nil }
