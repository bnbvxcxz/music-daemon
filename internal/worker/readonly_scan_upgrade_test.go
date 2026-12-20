package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestReadOnlyScanAndRootWalkErrorHelper(t *testing.T) {
	roDir := t.TempDir()
	guard := tagger.NewPathGuard(nil, []string{roDir})
	scn := scanner.New(scanner.RootConfig{ReadOnlyRoots: []string{roDir}}, nil)
	w := NewWorker(Config{ReadOnlyRoots: []string{roDir}}, nil, nil, nil, nil, nil, nil, guard, scn, nil, nil)
	if err := w.handleLibraryScan(context.Background()); err != nil {
		t.Fatalf("handleLibraryScan with read-only root failed: %v", err)
	}

	if got := scanner.FilterHealthyRoots([]string{roDir}, []scanner.ScanError{{Path: roDir + "/bad.mp3", Err: errors.New("probe")}}); len(got) != 1 || got[0] != roDir {
		t.Fatalf("single-file probe error must not filter out healthy root, got %v", got)
	}
	if got := scanner.FilterHealthyRoots([]string{roDir}, []scanner.ScanError{{Path: roDir, Err: errors.New("permission denied")}}); len(got) != 0 {
		t.Fatalf("root-level walk error must filter out failed root, got %v", got)
	}
}

func TestUpgradePassDispatch(t *testing.T) {
	w := NewWorker(Config{}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	var called atomic.Int32
	w.SetUpgradePassFn(func(context.Context) error {
		called.Add(1)
		return nil
	})
	job := &Job{ID: 1, Kind: JobKindUpgradePass}
	if err := w.Dispatch(context.Background(), job); err != nil {
		t.Fatalf("Dispatch JobKindUpgradePass: %v", err)
	}
	if called.Load() != 1 {
		t.Fatalf("expected upgradePassFn called once, got %d", called.Load())
	}
}
