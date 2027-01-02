package worker

import (
	"context"
	"sync"
	"time"
)

type workerLane struct {
	name            string
	kinds           []string
	honorsMBBreaker bool
}

var (
	laneAcquisition = workerLane{
		name:            "acquisition",
		kinds:           []string{JobKindReleaseAcquire, JobKindRecordingAcquire},
		honorsMBBreaker: true,
	}
	laneMetadataMB = workerLane{
		name:            "metadata",
		kinds:           []string{JobKindArtistMonitor, JobKindArtistSync, JobKindMetadataMatch, JobKindManualAlbumMatch, JobKindUploadMatch},
		honorsMBBreaker: true,
	}
	laneMaintenance = workerLane{
		name:            "maintenance",
		kinds:           []string{JobKindLibraryScan, JobKindLibraryOrganize, JobKindLyricsBackfill, JobKindReplayGainPass, JobKindUpgradePass, JobKindImportListSync, JobKindUploadExtract, JobKindUploadImport},
		honorsMBBreaker: false,
	}
	defaultWorkerLanes = []workerLane{laneAcquisition, laneMetadataMB, laneMaintenance}
)

func (w *Worker) ensureLaneWakeCh() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.laneWakeCh {
		if w.laneWakeCh[i] == nil {
			w.laneWakeCh[i] = make(chan struct{}, 1)
		}
	}
}

func (w *Worker) runLanes(ctx context.Context) error {
	w.ensureLaneWakeCh()
	var wg sync.WaitGroup
	for i, lane := range defaultWorkerLanes {
		wakeCh := w.laneWakeCh[i]
		wg.Add(1)
		go func(l workerLane, ch chan struct{}) {
			defer wg.Done()
			w.runLaneLoop(ctx, l, ch)
		}(lane, wakeCh)
	}
	wg.Wait()
	return ctx.Err()
}

func (w *Worker) runLaneLoop(ctx context.Context, lane workerLane, wakeCh chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
			if lane.honorsMBBreaker {
				now := time.Now().UTC()
				if until := w.mbBreakerOpenUntil(now); until.After(now) {
					wait := min(until.Sub(now), 1*time.Minute)
					t := time.NewTimer(wait)
					select {
					case <-ctx.Done():
						t.Stop()
						return
					case <-t.C:
					}
					continue
				}
			}
			worked, err := w.RunLaneOnce(ctx, lane)
			if err != nil && ctx.Err() != nil {
				return
			}
			if !worked {
				t := time.NewTimer(w.cfg.PollInterval)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-wakeCh:
					t.Stop()
				case <-t.C:
				}
			}
		}
	}
}

// RunLaneOnce claims and executes at most one due job belonging to lane.
func (w *Worker) RunLaneOnce(ctx context.Context, lane workerLane) (bool, error) {
	if paused, err := w.queue.IsQueuePaused(ctx); err == nil && paused {
		return false, nil
	}
	if lane.honorsMBBreaker {
		now := time.Now().UTC()
		if until := w.mbBreakerOpenUntil(now); until.After(now) {
			return false, nil
		}
	}
	var job *Job
	var err error
	if lc, ok := w.queue.(LaneClaimer); ok {
		job, err = lc.ClaimNextByKinds(ctx, w.cfg.LeaseDuration, lane.kinds)
	} else {
		job, err = w.queue.ClaimNext(ctx, w.cfg.LeaseDuration)
	}
	if err != nil || job == nil {
		return false, err
	}
	return w.executeJob(ctx, job)
}
