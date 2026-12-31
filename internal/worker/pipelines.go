package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

// MusicBrainzClient represents MusicBrainzClient data.
type MusicBrainzClient interface {
	GetRelease(ctx context.Context, mbid string) (domain.Release, error)
	ResolveBestRelease(ctx context.Context, releaseGroupMBID string) (domain.Release, error)
	ListArtistReleaseGroups(ctx context.Context, artistMBID string) ([]domain.ReleaseGroup, error)
}

// ReleaseGroupLister is an optional extension of MusicBrainzClient for cross-edition fallback.
type ReleaseGroupLister interface {
	GetReleaseGroupReleases(ctx context.Context, releaseGroupMBID string) ([]domain.Release, error)
}

// RecordingLookup is an optional extension of MusicBrainzClient for recording-level metadata enrichment.
type RecordingLookup interface {
	GetRecording(ctx context.Context, recordingMBID string) (domain.TrackManifest, error)
}

// ReleaseSearcher is an optional extension of MusicBrainzClient for release search during background MBID auto-matching.
type ReleaseSearcher interface {
	SearchReleases(ctx context.Context, query string, limit int) ([]domain.Release, error)
}

type mbOutageChecker interface {
	OutageUntil() time.Time
}

// SlskdClient represents SlskdClient data.
type SlskdClient interface {
	SearchAndPoll(ctx context.Context, searchText string, opts slskd.SearchOptions) (slskd.Search, error)
	EnqueueBatch(ctx context.Context, username string, files []slskd.EnqueueFile) (slskd.EnqueueResult, error)
	WaitForTransfers(ctx context.Context, username string, transferIDs []string) ([]slskd.Transfer, error)
	DeleteTransfer(ctx context.Context, username, transferID string, remove bool) error
	TranslatePath(remotePath string) (string, error)
}

// YtdlpClient represents YtdlpClient data.
type YtdlpClient interface {
	DownloadRecording(ctx context.Context, req matcher.TrackRequest, qCtx ytdlp.QueryContext, outDir string) (ytdlp.DownloadOutcome, error)
}

// SubsonicNotifier represents SubsonicNotifier data.
type SubsonicNotifier interface {
	TriggerScan()
}

// CoverArtFetcher is the consumer-side I/O seam for fetching release cover art bytes.
type CoverArtFetcher interface {
	FetchCoverArt(ctx context.Context, rel domain.Release) ([]byte, string, error)
}

// MBAdapter wraps *mb.Client so all MusicBrainz calls share one rate limiter and circuit breaker.
type MBAdapter struct {
	Client *mb.Client
}

// NewMBAdapter performs NewMBAdapter.
func NewMBAdapter(client *mb.Client, baseURL, userAgent string) *MBAdapter {
	if client == nil {
		var opts []mb.Option
		if strings.TrimSpace(baseURL) != "" {
			opts = append(opts, mb.WithBaseURL(baseURL))
		}
		if strings.TrimSpace(userAgent) != "" {
			opts = append(opts, mb.WithUserAgent(userAgent))
		}
		client = mb.NewClient(opts...)
	}
	return &MBAdapter{Client: client}
}

// GetRelease implements GetRelease.
func (a *MBAdapter) GetRelease(ctx context.Context, mbid string) (domain.Release, error) {
	return a.Client.GetRelease(ctx, mbid)
}

// ResolveBestRelease implements ResolveBestRelease.
func (a *MBAdapter) ResolveBestRelease(ctx context.Context, releaseGroupMBID string) (domain.Release, error) {
	return a.Client.ResolveBestRelease(ctx, releaseGroupMBID)
}

// ListArtistReleaseGroups implements ListArtistReleaseGroups.
func (a *MBAdapter) ListArtistReleaseGroups(ctx context.Context, artistMBID string) ([]domain.ReleaseGroup, error) {
	return a.Client.ListArtistReleaseGroups(ctx, artistMBID)
}

// GetReleaseGroupReleases implements GetReleaseGroupReleases.
func (a *MBAdapter) GetReleaseGroupReleases(ctx context.Context, releaseGroupMBID string) ([]domain.Release, error) {
	return a.Client.GetReleaseGroupReleases(ctx, releaseGroupMBID)
}

// GetRecording implements GetRecording.
func (a *MBAdapter) GetRecording(ctx context.Context, recordingMBID string) (domain.TrackManifest, error) {
	return a.Client.GetRecording(ctx, recordingMBID)
}

// SearchReleases implements ReleaseSearcher.
func (a *MBAdapter) SearchReleases(ctx context.Context, query string, limit int) ([]domain.Release, error) {
	return a.Client.SearchReleases(ctx, query, limit)
}

// OutageUntil returns the underlying MusicBrainz client's background pause deadline, if any.
func (a *MBAdapter) OutageUntil() time.Time {
	if a == nil || a.Client == nil {
		return time.Time{}
	}
	return a.Client.OutageUntil()
}

// ArtistMonitorPayload represents ArtistMonitorPayload data.
type ArtistMonitorPayload struct {
	ArtistMBID string `json:"artist_mbid"`
	ArtistName string `json:"artist_name"`
}

// ReleaseAcquirePayload represents ReleaseAcquirePayload data.
type ReleaseAcquirePayload struct {
	WantedID          int64                  `json:"wanted_id"`
	ReleaseMBID       string                 `json:"release_mbid"`
	ReleaseGroupMBID  string                 `json:"release_group_mbid"`
	ArtistName        string                 `json:"artist_name"`
	Title             string                 `json:"title"`
	SearchQuery       string                 `json:"search_query,omitempty"`
	PreferredPeer     string                 `json:"preferred_peer,omitempty"`
	PreferredDir      string                 `json:"preferred_dir,omitempty"`
	ForceReplace      bool                   `json:"force_replace,omitempty"`
	FallbackTracks    []domain.TrackManifest `json:"fallback_tracks,omitempty"`
	Origin            string                 `json:"origin,omitempty"`
	AutoQueued        bool                   `json:"auto_queued,omitempty"`
	Manual            bool                   `json:"manual,omitempty"`
	ReusedTracksByRec map[string]string      `json:"-"`
}

// RecordingAcquirePayload represents RecordingAcquirePayload data.
type RecordingAcquirePayload struct {
	WantedID          int64    `json:"wanted_id"`
	RecordingMBID     string   `json:"recording_mbid"`
	ArtistName        string   `json:"artist_name"`
	ArtistAliases     []string `json:"artist_aliases,omitempty"`
	AlbumName         string   `json:"album_name,omitempty"`
	Title             string   `json:"title"`
	DurationMS        int      `json:"duration_ms,omitempty"`
	PreferYtdlp       bool     `json:"prefer_ytdlp,omitempty"`
	ForceReplace      bool     `json:"force_replace,omitempty"`
	PreferredPeer     string   `json:"preferred_peer,omitempty"`
	PreferredFilename string   `json:"preferred_filename,omitempty"`
}

// LibraryScanPayload represents LibraryScanPayload data.
type LibraryScanPayload struct {
	Reason string `json:"reason,omitempty"`
	Full   bool   `json:"full,omitempty"`
}

// LyricsBackfillPayload represents LyricsBackfillPayload data.
type LyricsBackfillPayload struct {
	Paths []string `json:"paths,omitempty"`
	Limit int      `json:"limit,omitempty"`
}

// Config represents Config data.
type Config struct {
	MusicRoot        string
	StagingRoot      string
	QuarantineDir    string
	ReadOnlyRoots    []string
	CoverArtBaseURL  string
	PollInterval     time.Duration
	SweepInterval    time.Duration
	LeaseDuration    time.Duration
	QualityProfile   judge.QualityProfile
	PathRules        tagger.PathRulesConfig
	HygieneDefaults  *HygieneConfig
	AcoustIDAPIKey   string
	FpcalcBin        string
	MinFreeDiskBytes int64 // 0 = DefaultMinFreeDiskBytes (2 GiB); <0 = disabled
}

// Worker represents Worker data.
type Worker struct {
	mu                  sync.RWMutex
	cfg                 Config
	st                  *store.Store
	queue               JobQueue
	mb                  MusicBrainzClient
	slskd               SlskdClient
	ytdlp               YtdlpClient
	tagger              *tagger.Tagger
	guard               *tagger.PathGuard
	scanner             *scanner.Scanner
	lyrics              *lyrics.Service
	subsonic            SubsonicNotifier
	validator           *QuarantineValidator
	scheduler           *UsageScheduler
	health              *domain.ServiceHealthRegistry
	releaseChecker      *slskd.ReleaseChecker
	acoustid            *AcoustIDClient
	secretKey           []byte
	coverHTTP           *http.Client
	coverFetcher        CoverArtFetcher
	diskSpaceFn         func(path string, minBytes uint64) error
	probe               probeState
	onHygieneWrite      func()
	upgradePassFn       func(context.Context) error
	albumLockMu         sync.Mutex
	albumLocks          map[string]*albumLockEntry
	deferMu             sync.Mutex
	deferCounts         map[int64]deferTracker
	active              *ActiveDownloadRegistry
	wakeCh              chan struct{}
	lastBreakerWarnUnix atomic.Int64
	mbCooldownUntilUnix atomic.Int64
	mbOutageStreak      atomic.Int64
}

type probeState struct {
	mu               sync.Mutex
	timeout          time.Duration
	consecTimeouts   int
	nextAllowedAt    time.Time
	consecConnecting int
	nowFn            func() time.Time
}

type albumLockEntry struct {
	mu   sync.Mutex
	refs int
}

type deferTracker struct {
	count     int
	firstSeen time.Time
}

// CancelWanted cancels an in-flight acquisition job for wantedID and cleans up its remote transfers.
func (w *Worker) CancelWanted(ctx context.Context, wantedID int64) bool {
	if w == nil || w.active == nil {
		return false
	}
	return w.active.CancelWanted(ctx, wantedID)
}

// ClearCanceledWanted clears any cancellation tombstone for wantedID when re-queued.
func (w *Worker) ClearCanceledWanted(wantedID int64) {
	if w == nil || w.active == nil {
		return
	}
	w.active.ClearCanceled(wantedID)
}

// Wake nudges the worker loop to poll immediately instead of waiting for PollInterval.
func (w *Worker) Wake() {
	if w == nil || w.wakeCh == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *Worker) lockAlbumDir(dir string) func() {
	clean := filepath.Clean(dir)
	w.albumLockMu.Lock()
	if w.albumLocks == nil {
		w.albumLocks = make(map[string]*albumLockEntry)
	}
	ent, ok := w.albumLocks[clean]
	if !ok {
		ent = &albumLockEntry{}
		w.albumLocks[clean] = ent
	}
	ent.refs++
	w.albumLockMu.Unlock()
	ent.mu.Lock()
	return func() {
		ent.mu.Unlock()
		w.albumLockMu.Lock()
		ent.refs--
		if ent.refs <= 0 {
			delete(w.albumLocks, clean)
		}
		w.albumLockMu.Unlock()
	}
}

// NewWorker performs NewWorker.
func NewWorker(
	cfg Config,
	st *store.Store,
	queue JobQueue,
	mbClient MusicBrainzClient,
	slskdClient SlskdClient,
	ytdlpClient YtdlpClient,
	tgr *tagger.Tagger,
	guard *tagger.PathGuard,
	scn *scanner.Scanner,
	lyr *lyrics.Service,
	sub SubsonicNotifier,
) *Worker {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = 30 * time.Second
	}
	if cfg.LeaseDuration <= 0 {
		cfg.LeaseDuration = defaultLeaseDuration
	}
	if len(cfg.QualityProfile.Order) == 0 {
		cfg.QualityProfile = judge.DefaultQualityProfile()
	}
	return &Worker{
		cfg:            cfg,
		st:             st,
		queue:          queue,
		mb:             mbClient,
		slskd:          slskdClient,
		ytdlp:          ytdlpClient,
		tagger:         tgr,
		guard:          guard,
		scanner:        scn,
		lyrics:         lyr,
		subsonic:       sub,
		active:         NewActiveDownloadRegistry(),
		releaseChecker: slskd.NewReleaseChecker(),
		wakeCh:         make(chan struct{}, 1),
	}
}

func (w *Worker) startBackgroundLoops(ctx context.Context, sweepInterval, healthInterval, cadenceInterval time.Duration) func() {
	if sweepInterval <= 0 {
		sweepInterval = 30 * time.Second
	}
	if healthInterval <= 0 {
		healthInterval = 10 * time.Second
	}
	if cadenceInterval <= 0 {
		cadenceInterval = 1 * time.Minute
	}
	cadenceState := w.loadCadenceTracker(ctx, time.Now())
	var bgWG sync.WaitGroup

	bgWG.Add(3)
	go func() {
		defer bgWG.Done()
		t := time.NewTicker(sweepInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if w.queue != nil {
					domain.RunSafe("worker sweepExpiredLeases", func() { _, _ = w.queue.SweepExpiredLeases(ctx) })
				}
				if w.st != nil && w.st.HasDB() {
					domain.RunSafe("worker reconcileStaleActiveWanted", func() {
						if n, err := w.st.Wanted().ReconcileStaleActiveWanted(ctx); err != nil {
							log.Printf("WARN reconcile stale active wanted: %v", err)
						} else if n > 0 {
							log.Printf("worker reconciled %d stale searching/downloading wanted item(s)", n)
						}
					})
				}
			}
		}
	}()
	go func() {
		defer bgWG.Done()
		domain.RunSafe("worker probeServices", func() { w.probeServices(ctx) })
		t := time.NewTicker(healthInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				domain.RunSafe("worker probeServices", func() { w.probeServices(ctx) })
			}
		}
	}()
	go func() {
		defer bgWG.Done()
		t := time.NewTicker(cadenceInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case tick := <-t.C:
				domain.RunSafe("worker runPeriodicCadence", func() { w.runPeriodicCadence(ctx, tick, &cadenceState) })
			}
		}
	}()
	return bgWG.Wait
}

// Start implements Start.
func (w *Worker) Start(ctx context.Context) error {
	w.cleanupOrphanedTempRoots(ctx, 5*time.Minute)
	if w.st.HasDB() {
		if n, err := w.st.Wanted().ReconcileStaleActiveWanted(ctx); err != nil {
			log.Printf("WARN reconcile stale active wanted: %v", err)
		} else if n > 0 {
			log.Printf("worker reconciled %d stale searching/downloading wanted item(s) back to pending", n)
		}
	}
	if w.queue != nil {
		_, _ = w.queue.SweepExpiredLeases(ctx)
	}
	stopLoops := w.startBackgroundLoops(ctx, w.cfg.SweepInterval, 10*time.Second, 1*time.Minute)
	defer stopLoops()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			now := time.Now().UTC()
			if until := w.mbBreakerOpenUntil(now); until.After(now) {
				wait := min(until.Sub(now), 1*time.Minute)
				t := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-t.C:
				}
				continue
			}
			worked, err := w.RunOnce(ctx)
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if !worked {
				t := time.NewTimer(w.cfg.PollInterval)
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-w.wakeCh:
					t.Stop()
				case <-t.C:
				}
			}
		}
	}
}

// RunOnce implements RunOnce.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	if paused, err := w.queue.IsQueuePaused(ctx); err == nil && paused {
		return false, nil
	}
	now := time.Now().UTC()
	if until := w.mbBreakerOpenUntil(now); until.After(now) {
		return false, nil
	}
	job, err := w.queue.ClaimNext(ctx, w.cfg.LeaseDuration)
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}

	log.Printf("worker claimed job_id=%d kind=%s attempt=%d", job.ID, job.Kind, job.Attempts)
	start := time.Now()
	jobCtx, stopLease := w.startLeaseHeartbeat(ctx, job.ID)
	dispatchErr := w.dispatchSafe(jobCtx, job)
	stopLease()
	dur := time.Since(start).Round(time.Millisecond)
	if dispatchErr != nil {
		w.handleDispatchError(ctx, job, dur, dispatchErr)
		return true, dispatchErr
	}
	completeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.queue.Complete(completeCtx, job.ID); err != nil {
		log.Printf("ERROR worker job_id=%d kind=%s dur=%s complete_err=%v", job.ID, job.Kind, dur, err)
		return true, err
	}
	w.clearDeferCount(job.ID)
	w.mbOutageStreak.Store(0)
	log.Printf("worker completed job_id=%d kind=%s dur=%s", job.ID, job.Kind, dur)
	return true, nil
}

func (w *Worker) dispatchSafe(ctx context.Context, job *Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			domain.RecoverPanic(fmt.Sprintf("worker job_id=%d kind=%s", job.ID, job.Kind), r)
			err = fmt.Errorf("worker panic (%s): %v", job.Kind, r)
		}
	}()
	return w.Dispatch(ctx, job)
}

func (w *Worker) handleDispatchError(ctx context.Context, job *Job, dur time.Duration, dispatchErr error) {
	failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	dec := ClassifyAcquireError(job.Kind, dispatchErr, job.Attempts, job.MaxAttempts, time.Now().UTC())
	if dec.Action == AcquireActionDefer {
		now := time.Now().UTC()
		deferAt := dec.DeferUntil
		switch dec.Reason {
		case "musicbrainz_breaker":
			globalAt := w.nextMBBreakerDeferAt(deferAt)
			w.recordMBBreakerCooldown(globalAt)
			deferAt = globalAt
			if job.Kind == JobKindMetadataMatch {
				nextCount := w.peekDeferCount(job.ID) + 1
				if jobBackoffAt := now.Add(metadataMatchMBDeferBackoff(nextCount)); jobBackoffAt.After(deferAt) {
					deferAt = jobBackoffAt
				}
			}
			deferAt = addBreakerDeferJitter(deferAt)
		case "slskd_unavailable":
			deferAt = addBreakerDeferJitter(deferAt)
		}
		w.deferJob(failCtx, job, deferAt, dispatchErr, dec.Reason == "musicbrainz_breaker" || dec.Reason == "slskd_unavailable")
		switch dec.Reason {
		case "musicbrainz_breaker":
			w.logBreakerDeferral(job.ID, job.Kind, deferAt, dispatchErr)
		case "slskd_unavailable":
			domain.Debugf("worker deferred %s until %s (job_id=%d): %v", job.Kind, deferAt.UTC().Format(time.RFC3339), job.ID, dispatchErr)
		}
		if dec.MarkWantedDeferred {
			w.markWantedDeferred(failCtx, job, dispatchErr.Error())
		}
		return
	}
	if !errors.Is(dispatchErr, context.Canceled) || ctx.Err() == nil {
		log.Printf("ERROR worker job_id=%d kind=%s attempt=%d dur=%s err=%v", job.ID, job.Kind, job.Attempts, dur, dispatchErr)
	}
	w.clearDeferCount(job.ID)
	if dec.Permanent {
		if pf, ok := w.queue.(PermanentFailer); ok {
			if err := pf.FailPermanent(failCtx, job.ID, dispatchErr); err != nil {
				log.Printf("WARN worker permanent fail job_id=%d kind=%s: %v", job.ID, job.Kind, err)
			}
		} else if err := w.queue.Fail(failCtx, job.ID, dispatchErr); err != nil {
			log.Printf("WARN worker fail job_id=%d kind=%s: %v", job.ID, job.Kind, err)
		}
	} else if err := w.queue.Fail(failCtx, job.ID, dispatchErr); err != nil {
		log.Printf("WARN worker fail job_id=%d kind=%s: %v", job.ID, job.Kind, err)
	}
	if dec.MarkWantedDeferred {
		w.markWantedDeferred(failCtx, job, dispatchErr.Error())
	} else if dec.MarkExhaustedFail {
		w.markExhaustedWantedFailed(failCtx, job, dispatchErr)
	}
}

const (
	maxJobDeferrals = 20
	maxJobDeferAge  = 24 * time.Hour
)

func (w *Worker) clearDeferCount(jobID int64) {
	if jobID <= 0 {
		return
	}
	w.deferMu.Lock()
	delete(w.deferCounts, jobID)
	w.deferMu.Unlock()
}

func (w *Worker) peekDeferCount(jobID int64) int {
	if jobID <= 0 {
		return 0
	}
	w.deferMu.Lock()
	defer w.deferMu.Unlock()
	if w.deferCounts == nil {
		return 0
	}
	return w.deferCounts[jobID].count
}

func metadataMatchMBDeferBackoff(count int) time.Duration {
	switch {
	case count <= 1:
		return 1 * time.Minute
	case count == 2:
		return 2 * time.Minute
	case count == 3:
		return 5 * time.Minute
	case count == 4:
		return 15 * time.Minute
	default:
		return 30 * time.Minute
	}
}

func (w *Worker) deferLimitExceeded(jobID int64, now time.Time) bool {
	_, exceeded := w.deferLimitStep(jobID, now)
	return exceeded
}

func (w *Worker) deferLimitStep(jobID int64, now time.Time) (int, bool) {
	return w.deferLimitStepOpt(jobID, now, false)
}

func (w *Worker) deferLimitStepOpt(jobID int64, now time.Time, unlimited bool) (int, bool) {
	w.deferMu.Lock()
	defer w.deferMu.Unlock()
	if w.deferCounts == nil {
		w.deferCounts = make(map[int64]deferTracker)
	}
	if len(w.deferCounts) > 1000 {
		for id, entry := range w.deferCounts {
			if !entry.firstSeen.IsZero() && now.Sub(entry.firstSeen) > maxJobDeferAge {
				delete(w.deferCounts, id)
			}
		}
	}
	tr, ok := w.deferCounts[jobID]
	if !ok {
		tr = deferTracker{firstSeen: now}
	}
	tr.count++
	w.deferCounts[jobID] = tr
	if !unlimited && (tr.count > maxJobDeferrals || (!tr.firstSeen.IsZero() && now.Sub(tr.firstSeen) > maxJobDeferAge)) {
		delete(w.deferCounts, jobID)
		return tr.count, true
	}
	return tr.count, false
}

func (w *Worker) deferOrFailJob(ctx context.Context, job *Job, until time.Time, dispatchErr error) {
	w.deferJob(ctx, job, until, dispatchErr, false)
}

func (w *Worker) deferJob(ctx context.Context, job *Job, until time.Time, dispatchErr error, unlimited bool) {
	now := time.Now().UTC()
	count, exceeded := w.deferLimitStepOpt(job.ID, now, unlimited)
	if exceeded {
		if err := w.queue.Fail(ctx, job.ID, fmt.Errorf("deferral limit exceeded: %w", dispatchErr)); err != nil {
			log.Printf("WARN worker fail job_id=%d kind=%s: %v", job.ID, job.Kind, err)
		}
		return
	}
	if !unlimited && count > 1 {
		extra := min(time.Duration(1<<min(count-2, 5))*15*time.Second, 10*time.Minute)
		if minRunAt := now.Add(extra); until.Before(minRunAt) {
			until = minRunAt
		}
	}
	if deferrer, hasDefer := w.queue.(JobDeferrer); hasDefer {
		if err := deferrer.Defer(ctx, job.ID, until, dispatchErr.Error()); err != nil {
			log.Printf("WARN worker defer job_id=%d kind=%s: %v", job.ID, job.Kind, err)
		}
		return
	}
	if err := w.queue.Fail(ctx, job.ID, fmt.Errorf("deferral limit exceeded: %w", dispatchErr)); err != nil {
		log.Printf("WARN worker fail job_id=%d kind=%s: %v", job.ID, job.Kind, err)
	}
}

func (w *Worker) minFreeDiskBytes() uint64 {
	w.mu.RLock()
	v := w.cfg.MinFreeDiskBytes
	w.mu.RUnlock()
	if v < 0 {
		return 0
	}
	if v == 0 {
		return tagger.DefaultMinFreeDiskBytes
	}
	return uint64(v)
}

func (w *Worker) checkAcquisitionDiskSpace(dirs ...string) error {
	minBytes := w.minFreeDiskBytes()
	if minBytes == 0 {
		return nil
	}
	checkFn := w.diskSpaceFn
	if checkFn == nil {
		checkFn = tagger.CheckMinFreeSpace
	}
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		clean := strings.TrimSpace(d)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		if err := checkFn(clean, minBytes); err != nil {
			return err
		}
	}
	return nil
}

// ErrNoDownloaderConfigured indicates no downloader (slskd or yt-dlp) is configured/enabled.
var ErrNoDownloaderConfigured = errors.New("no downloader configured")

// ErrSlskdUnavailable indicates slskd is offline, connecting, or disconnected and acquire jobs should defer.
var ErrSlskdUnavailable = errors.New("slskd unavailable")

func slskdUnavailableDeferUntil(err error, now time.Time) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	if slskd.IsConnectingError(err) || errors.Is(err, slskd.ErrSearchConflict) {
		return now.Add(20 * time.Second), true
	}
	if errors.Is(err, ErrSlskdUnavailable) || errors.Is(err, slskd.ErrTransientOutage) {
		return now.Add(30 * time.Second), true
	}
	return time.Time{}, false
}

func (w *Worker) slskdUnavailableForAcquire() error {
	reg := w.HealthRegistry()
	if reg == nil {
		return nil
	}
	snap := reg.Slskd()
	if !snap.Configured {
		return nil
	}
	if snap.Connecting {
		return fmt.Errorf("%w: %w (%s)", ErrSlskdUnavailable, slskd.ErrSoulseekConnecting, snap.Detail)
	}
	if !snap.Reachable || snap.Disconnected {
		return fmt.Errorf("%w: %w (%s)", ErrSlskdUnavailable, slskd.ErrTransientOutage, snap.Detail)
	}
	return nil
}

func musicBrainzBreakerDeferUntil(err error, now time.Time) (time.Time, bool) {
	if err == nil || errors.Is(err, context.Canceled) {
		return time.Time{}, false
	}
	var circErr *httpclient.CircuitOpenError
	if errors.As(err, &circErr) {
		until := circErr.Until
		if until.Before(now) {
			until = now.Add(30 * time.Second)
		}
		return until.Add(2 * time.Second), true
	}
	if errors.Is(err, mb.ErrUpstreamPaused) || strings.Contains(err.Error(), "in cooldown until") {
		return now.Add(35 * time.Second), true
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusServiceUnavailable || apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode == http.StatusInternalServerError) {
		wait := 35 * time.Second
		if apiErr.RetryAfter > wait && apiErr.RetryAfter <= 5*time.Minute {
			wait = apiErr.RetryAfter
		}
		return now.Add(wait), true
	}
	var statusErr *httpclient.HTTPStatusError
	if errors.As(err, &statusErr) && (statusErr.StatusCode == http.StatusServiceUnavailable || statusErr.StatusCode == http.StatusTooManyRequests || statusErr.StatusCode == http.StatusInternalServerError) {
		return now.Add(35 * time.Second), true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return now.Add(35 * time.Second), true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return now.Add(35 * time.Second), true
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "tls handshake timeout") ||
		strings.Contains(lower, "context deadline exceeded") {
		return now.Add(35 * time.Second), true
	}
	return time.Time{}, false
}

func (w *Worker) mbBreakerOpenUntil(now time.Time) time.Time {
	var best time.Time
	if ns := w.mbCooldownUntilUnix.Load(); ns > 0 {
		if t := time.Unix(0, ns).UTC(); t.After(now) {
			best = t
		}
	}
	if checker, ok := w.mb.(mbOutageChecker); ok {
		if t := checker.OutageUntil().UTC(); t.After(now) && t.After(best) {
			best = t
		}
	}
	for _, cs := range httpclient.OpenCircuits() {
		if cs.State == "open" && strings.Contains(strings.ToLower(cs.Host), "musicbrainz") && cs.OpenUntil.After(now) && cs.OpenUntil.After(best) {
			best = cs.OpenUntil.UTC()
		}
	}
	return best
}

func (w *Worker) nextMBBreakerDeferAt(base time.Time) time.Time {
	now := time.Now().UTC()
	if cur := w.mbCooldownUntilUnix.Load(); cur > 0 {
		if prev := time.Unix(0, cur).UTC(); prev.After(now) {
			if base.Before(prev) {
				return prev
			}
			return base
		}
	}
	schedule := [...]time.Duration{
		35 * time.Second,
		1 * time.Minute,
		2 * time.Minute,
		5 * time.Minute,
		10 * time.Minute,
		15 * time.Minute,
	}
	streak := int(w.mbOutageStreak.Add(1))
	idx := min(max(streak-1, 0), len(schedule)-1)
	if until := now.Add(schedule[idx]); until.After(base) {
		return until
	}
	return base
}

func (w *Worker) recordMBBreakerCooldown(until time.Time) {
	ns := until.UTC().UnixNano()
	for {
		cur := w.mbCooldownUntilUnix.Load()
		if cur >= ns {
			return
		}
		if w.mbCooldownUntilUnix.CompareAndSwap(cur, ns) {
			return
		}
	}
}

func addBreakerDeferJitter(base time.Time) time.Time {
	jitter := time.Duration(1+rand.IntN(15)) * time.Second
	return base.Add(jitter)
}

func (w *Worker) logBreakerDeferral(jobID int64, kind string, runAt time.Time, err error) {
	label := domain.FirstNonEmpty(strings.TrimSpace(kind), "worker_job")
	nowUnix := time.Now().Unix()
	prev := w.lastBreakerWarnUnix.Load()
	if nowUnix-prev >= 30 && w.lastBreakerWarnUnix.CompareAndSwap(prev, nowUnix) {
		log.Printf("WARN %s deferred until %s due to MusicBrainz cooldown/circuit breaker (job_id=%d): %v",
			label, runAt.UTC().Format(time.RFC3339), jobID, err)
		return
	}
	domain.Debugf("%s deferred until %s (job_id=%d): %v", label, runAt.UTC().Format(time.RFC3339), jobID, err)
}

func (w *Worker) startLeaseHeartbeat(ctx context.Context, jobID int64) (context.Context, func()) {
	jobCtx, jobCancel := context.WithCancel(ctx)
	ext, ok := w.queue.(LeaseExtender)
	if !ok || jobID <= 0 {
		return jobCtx, jobCancel
	}
	lease := w.cfg.LeaseDuration
	if lease <= 0 {
		lease = defaultLeaseDuration
	}
	interval := lease / 3
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	hbCtx, hbCancel := context.WithCancel(jobCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				extCtx, extCancel := context.WithTimeout(context.WithoutCancel(hbCtx), 5*time.Second)
				err := ext.ExtendLease(extCtx, jobID, lease)
				extCancel()
				if errors.Is(err, store.ErrNotFound) {
					log.Printf("WARN worker lost lease for job_id=%d; canceling job context", jobID)
					jobCancel()
					return
				}
			}
		}
	}()
	return jobCtx, func() {
		hbCancel()
		<-done
		jobCancel()
	}
}

func (w *Worker) markExhaustedWantedFailed(ctx context.Context, job *Job, jobErr error) {
	if job == nil || !w.st.HasDB() {
		return
	}
	var payload struct {
		WantedID int64 `json:"wanted_id"`
	}
	if json.Unmarshal(job.Payload, &payload) != nil || payload.WantedID <= 0 {
		return
	}
	row, ok, err := w.st.Wanted().GetWanted(ctx, payload.WantedID)
	if err != nil || !ok {
		return
	}
	if domain.WantedStatus(row.Status).IsTerminal() {
		return
	}
	w.markWantedFailed(ctx, payload.WantedID, "", jobErr)
}

func (w *Worker) markWantedDeferred(ctx context.Context, job *Job, reason string) {
	if job == nil || !w.st.HasDB() {
		return
	}
	var payload struct {
		WantedID int64 `json:"wanted_id"`
	}
	if json.Unmarshal(job.Payload, &payload) != nil || payload.WantedID <= 0 {
		return
	}
	row, ok, err := w.st.Wanted().GetWanted(ctx, payload.WantedID)
	if err != nil || !ok {
		return
	}
	if domain.WantedStatus(row.Status).IsTerminal() {
		return
	}
	_ = w.st.Wanted().UpdateWantedStatus(ctx, payload.WantedID, domain.WantedStatusPending, "paused: "+reason)
}

// Dispatch implements Dispatch.
func (w *Worker) Dispatch(ctx context.Context, job *Job) error {
	switch job.Kind {
	case JobKindArtistMonitor:
		var p ArtistMonitorPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return fmt.Errorf("decode artist_monitor payload: %w", err)
		}
		return w.handleArtistMonitor(ctx, p)
	case JobKindArtistSync:
		var p ArtistSyncPayload
		if len(job.Payload) > 0 {
			_ = json.Unmarshal(job.Payload, &p)
		}
		return w.handleArtistSync(ctx, p)
	case JobKindReleaseAcquire:
		var p ReleaseAcquirePayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return fmt.Errorf("decode release_acquire payload: %w", err)
		}
		jobCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		unregister := w.active.Register(p.WantedID, job.ID, cancel)
		defer unregister()
		return w.handleReleaseAcquire(jobCtx, p)
	case JobKindRecordingAcquire:
		var p RecordingAcquirePayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return fmt.Errorf("decode recording_acquire payload: %w", err)
		}
		jobCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		unregister := w.active.Register(p.WantedID, job.ID, cancel)
		defer unregister()
		return w.handleRecordingAcquire(jobCtx, p)
	case JobKindLibraryScan:
		var p LibraryScanPayload
		if len(job.Payload) > 0 {
			_ = json.Unmarshal(job.Payload, &p)
		}
		return w.handleLibraryScanMode(ctx, p.Full)
	case JobKindLyricsBackfill:
		var p LyricsBackfillPayload
		if len(job.Payload) > 0 {
			_ = json.Unmarshal(job.Payload, &p)
		}
		return w.handleLyricsBackfill(ctx, p)
	case JobKindUpgradePass:
		return w.handleUpgradePass(ctx)
	case JobKindMetadataMatch:
		var p MetadataMatchPayload
		if len(job.Payload) > 0 {
			_ = json.Unmarshal(job.Payload, &p)
		}
		return w.handleMetadataMatch(ctx, p)
	default:
		return fmt.Errorf("unknown job kind %q", job.Kind)
	}
}

// SetUpgradePassFn configures the callback executed by JobKindUpgradePass.
func (w *Worker) SetUpgradePassFn(fn func(context.Context) error) {
	w.mu.Lock()
	w.upgradePassFn = fn
	w.mu.Unlock()
}

// SetSecretKey configures the 32-byte AES-256-GCM key used to decrypt stored secrets.
func (w *Worker) SetSecretKey(key []byte) {
	w.mu.Lock()
	w.secretKey = append([]byte(nil), key...)
	w.mu.Unlock()
}

// SetValidator overrides the quarantine validator used before importing audio.
func (w *Worker) SetValidator(v *QuarantineValidator) {
	w.mu.Lock()
	w.validator = v
	w.mu.Unlock()
}

// SetScheduler attaches the UsageScheduler for heavy job gating and webhook hooks.
func (w *Worker) SetScheduler(s *UsageScheduler) {
	w.mu.Lock()
	w.scheduler = s
	w.mu.Unlock()
}

// SetDownloaders updates live slskd, yt-dlp, and OpenSubsonic clients without restart.
func (w *Worker) SetDownloaders(s SlskdClient, y YtdlpClient, sub SubsonicNotifier) {
	w.mu.Lock()
	w.slskd = s
	w.ytdlp = y
	w.subsonic = sub
	w.mu.Unlock()
}

// SetPathRules updates the worker's path organization rules at runtime.
func (w *Worker) SetPathRules(rules tagger.PathRulesConfig) {
	w.mu.Lock()
	w.cfg.PathRules = rules
	w.mu.Unlock()
}

// SetQualityProfile updates the worker's quality profile at runtime.
func (w *Worker) SetQualityProfile(profile judge.QualityProfile) {
	w.mu.Lock()
	w.cfg.QualityProfile = profile
	w.mu.Unlock()
}

func (w *Worker) liveClients() (SlskdClient, YtdlpClient, SubsonicNotifier) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.slskd, w.ytdlp, w.subsonic
}

func (w *Worker) livePathRules(ctx context.Context) tagger.PathRulesConfig {
	w.mu.RLock()
	rules := w.cfg.PathRules
	w.mu.RUnlock()
	if w.st.HasDB() {
		if raw, _, ok, err := w.st.State().Get(ctx, "path_rules"); err == nil && ok && raw != "" {
			var saved tagger.PathRulesConfig
			if json.Unmarshal([]byte(raw), &saved) == nil && saved.StandardTemplate != "" {
				return saved
			}
		}
	}
	if rules.StandardTemplate == "" {
		return tagger.DefaultPathRulesConfig()
	}
	return rules
}

// SetDirectoryConfig updates MusicRoot, StagingRoot, QuarantineDir (if derived), and ReadOnlyRoots at runtime.
func (w *Worker) SetDirectoryConfig(musicRoot, stagingRoot string, readOnlyRoots []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	oldDefaultQuarantine := ""
	if strings.TrimSpace(w.cfg.StagingRoot) != "" {
		oldDefaultQuarantine = filepath.Join(w.cfg.StagingRoot, "quarantine")
	}
	if mr := strings.TrimSpace(musicRoot); mr != "" {
		w.cfg.MusicRoot = mr
	}
	if sr := strings.TrimSpace(stagingRoot); sr != "" {
		w.cfg.StagingRoot = sr
		if strings.TrimSpace(w.cfg.QuarantineDir) == "" || w.cfg.QuarantineDir == oldDefaultQuarantine {
			w.cfg.QuarantineDir = filepath.Join(sr, "quarantine")
		}
	}
	w.cfg.ReadOnlyRoots = append([]string(nil), readOnlyRoots...)
}

func (w *Worker) dirs() (musicRoot, stagingRoot, quarantineDir string) {
	w.mu.RLock()
	musicRoot = w.cfg.MusicRoot
	stagingRoot = w.cfg.StagingRoot
	quarantineDir = w.cfg.QuarantineDir
	w.mu.RUnlock()
	return musicRoot, stagingRoot, quarantineDir
}

func (w *Worker) liveQualityProfile(ctx context.Context) judge.QualityProfile {
	w.mu.RLock()
	profile := w.cfg.QualityProfile
	w.mu.RUnlock()
	if len(profile.Order) == 0 {
		profile = judge.DefaultQualityProfile()
	}
	if w.st.HasDB() {
		raw, _, ok, err := w.st.State().Get(ctx, store.StateKeyDefaultRule)
		if err == nil && ok && raw != "" {
			var saved struct {
				QualityProfile string `json:"quality_profile"`
				MaxTier        string `json:"max_tier"`
				TierOrder      string `json:"tier_order"`
				CutoffTier     string `json:"cutoff_tier"`
			}
			if json.Unmarshal([]byte(raw), &saved) == nil {
				profile = buildQualityProfileFromRule(saved.QualityProfile, saved.MaxTier, saved.TierOrder, saved.CutoffTier)
			}
		}
	}
	return profile
}

func applyCustomTierOrder(prof *judge.QualityProfile, tierOrder string) {
	if strings.TrimSpace(tierOrder) == "" {
		return
	}
	var custom []judge.QualityTier
	seen := make(map[judge.QualityTier]bool)
	for _, tok := range strings.Split(tierOrder, ",") {
		t := judge.QualityTier(strings.TrimSpace(strings.ToLower(tok)))
		if t != "" && !seen[t] {
			seen[t] = true
			custom = append(custom, t)
		}
	}
	if len(custom) > 0 {
		prof.Order = custom
		prof.Enabled = custom
	}
}

func applyMaxTierCap(prof *judge.QualityProfile, maxTier string) {
	capStr := strings.TrimSpace(strings.ToLower(maxTier))
	if capStr == "" {
		return
	}
	capRank := -1
	for i, t := range judge.DefaultTierOrder {
		if string(t) == capStr {
			capRank = i
			break
		}
	}
	if capRank < 0 {
		return
	}
	allowed := make(map[judge.QualityTier]bool)
	for i := capRank; i < len(judge.DefaultTierOrder); i++ {
		allowed[judge.DefaultTierOrder[i]] = true
	}
	prof.Order = filterAllowedTiers(prof.Order, allowed)
	prof.Enabled = filterAllowedTiers(prof.Enabled, allowed)
	if !allowed[prof.Cutoff] && len(prof.Order) > 0 {
		prof.Cutoff = prof.Order[0]
	}
}

func filterAllowedTiers(tiers []judge.QualityTier, allowed map[judge.QualityTier]bool) []judge.QualityTier {
	var out []judge.QualityTier
	for _, t := range tiers {
		if allowed[t] {
			out = append(out, t)
		}
	}
	return out
}

func buildQualityProfileFromRule(name, maxTier, tierOrder, cutoffTier string) judge.QualityProfile {
	var prof judge.QualityProfile
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "flac_only":
		prof = judge.LosslessOnlyProfile()
	case "320_or_better":
		prof = judge.QualityProfile{
			Order:   []judge.QualityTier{judge.TierFLACHiRes, judge.TierFLACStandard, judge.TierOtherLossless, judge.TierOpus, judge.TierMP3320, judge.TierM4A320},
			Enabled: []judge.QualityTier{judge.TierFLACHiRes, judge.TierFLACStandard, judge.TierOtherLossless, judge.TierOpus, judge.TierMP3320, judge.TierM4A320},
			Cutoff:  judge.TierMP3320,
		}
	case "any_acceptable":
		prof = judge.DefaultQualityProfile()
		prof.Cutoff = judge.TierMP3192
	default:
		prof = judge.DefaultQualityProfile()
	}
	applyCustomTierOrder(&prof, tierOrder)
	applyMaxTierCap(&prof, maxTier)
	if ct := strings.TrimSpace(strings.ToLower(cutoffTier)); ct != "" {
		prof.Cutoff = judge.QualityTier(ct)
	}
	return prof
}

func (w *Worker) loadHygieneConfig(ctx context.Context) HygieneConfig {
	cfg := DefaultHygieneConfig()
	if w.cfg.HygieneDefaults != nil {
		cfg = *w.cfg.HygieneDefaults
	}
	if !w.st.HasDB() {
		return cfg
	}
	if raw, _, ok, err := w.st.State().Get(ctx, "hygiene_config"); err == nil && ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg
}

func hasMultipleDiscs(tracks []domain.TrackManifest) bool {
	seen := 0
	for _, t := range tracks {
		d := t.DiscNumber
		if d <= 0 {
			d = 1
		}
		if seen == 0 {
			seen = d
		} else if d != seen {
			return true
		}
	}
	return false
}

// SweepOrphanedStaging removes stale temporary directories and unreferenced files
// older than maxAge inside StagingRoot.

// SetOnHygieneWrite registers a callback invoked after hygiene tag writes.
func (w *Worker) SetOnHygieneWrite(fn func()) {
	w.mu.Lock()
	w.onHygieneWrite = fn
	w.mu.Unlock()
}

// SetHealthRegistry implements SetHealthRegistry.
func (w *Worker) SetHealthRegistry(reg *domain.ServiceHealthRegistry) {
	w.mu.Lock()
	w.health = reg
	w.mu.Unlock()
}

// HealthRegistry returns the attached ServiceHealthRegistry, if any.
func (w *Worker) HealthRegistry() *domain.ServiceHealthRegistry {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.health
}

// SetReleaseChecker overrides the slskd GitHub release checker (primarily for tests).
func (w *Worker) SetReleaseChecker(rc *slskd.ReleaseChecker) {
	w.mu.Lock()
	w.releaseChecker = rc
	w.mu.Unlock()
}

// ProbeServicesNow triggers an immediate background service health probe.
func (w *Worker) ProbeServicesNow(ctx context.Context) {
	w.probeServices(ctx)
}

const (
	defaultSlskdProbeTimeout       = 15 * time.Second
	slskdProbeHealthyInterval      = 30 * time.Second
	slskdProbeTimeoutBaseBackoff   = 30 * time.Second
	slskdProbeMaxConnectingStrikes = 3
)

func (w *Worker) probeNow() time.Time {
	if w.probe.nowFn != nil {
		return w.probe.nowFn()
	}
	return time.Now()
}

func isProbeTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	return errors.As(err, &netErr) && netErr.Timeout()
}

func (w *Worker) probeServices(ctx context.Context) {
	w.probe.mu.Lock()
	defer w.probe.mu.Unlock()

	reg := w.HealthRegistry()
	if reg == nil || ctx.Err() != nil {
		return
	}
	slskdCli, _, _ := w.liveClients()
	if slskdCli == nil {
		w.probe.consecTimeouts = 0
		w.probe.nextAllowedAt = time.Time{}
		w.probe.consecConnecting = 0
		reg.SetSlskd(domain.SlskdHealthSnapshot{Configured: false})
		return
	}
	now := w.probeNow()
	if !w.probe.nextAllowedAt.IsZero() && now.Before(w.probe.nextAllowedAt) {
		return
	}
	prober, ok := slskdCli.(interface {
		TestConnection(context.Context) (slskd.ApplicationStatus, error)
	})
	if !ok {
		return
	}
	timeout := w.probe.timeout
	if timeout <= 0 {
		timeout = defaultSlskdProbeTimeout
	}
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	st, err := prober.TestConnection(pCtx)
	cancel()

	if isProbeTimeoutErr(err) {
		w.probe.consecTimeouts++
		shift := min(w.probe.consecTimeouts-1, 4)
		backoff := slskdProbeTimeoutBaseBackoff << shift
		w.probe.nextAllowedAt = w.probeNow().Add(backoff)
		if w.probe.consecTimeouts == 1 {
			log.Printf("WARN slskd probe timed out (backing off %s): %v", backoff, err)
		} else {
			log.Printf("DEBUG slskd probe timed out (%d consecutive, backing off %s): %v", w.probe.consecTimeouts, backoff, err)
		}
	} else {
		w.probe.consecTimeouts = 0
		w.probe.nextAllowedAt = time.Time{}
	}

	snap := w.buildSlskdProbeSnapshot(ctx, slskdCli, st, err)
	if err == nil && !snap.Connecting && !snap.Disconnected {
		w.probe.nextAllowedAt = w.probeNow().Add(slskdProbeHealthyInterval)
	}

	// Re-check that the active client wasn't swapped or cleared while probing.
	curCli, _, _ := w.liveClients()
	if curCli != slskdCli || ctx.Err() != nil {
		return
	}
	switch {
	case err != nil:
		reg.Set("slskd", false, err.Error())
	case snap.Disconnected:
		reg.Set("slskd", false, snap.Detail)
	default:
		reg.Set("slskd", true, snap.Detail)
	}
	reg.SetSlskd(snap)
}

func (w *Worker) buildSlskdProbeSnapshot(ctx context.Context, slskdCli SlskdClient, st slskd.ApplicationStatus, probeErr error) domain.SlskdHealthSnapshot {
	snap := domain.SlskdHealthSnapshot{
		Configured:          true,
		Version:             st.Version,
		ShareAutoRescan:     st.ShareAutoRescan,
		ShareCacheRetention: st.ShareCacheRetention,
		UploadSlots:         st.UploadSlots,
		UploadSpeedLimit:    st.UploadSpeedLimit,
		UploadThrottled:     st.UploadThrottled,
		CheckedAt:           w.probeNow().UTC(),
	}
	if probeErr != nil {
		w.probe.consecConnecting = 0
		snap.Detail = probeErr.Error()
		if slskd.IsBanOrLogoutError(probeErr) || slskd.IsSoulseekBanText(probeErr.Error()) {
			snap.Disconnected = true
			snap.BanReason = "slskd: banned / disconnected from Soulseek (" + probeErr.Error() + ")"
			log.Printf("ERROR slskd probe: %s", snap.BanReason)
		}
		return snap
	}
	snap.Reachable = true
	switch {
	case st.IsConnecting():
		w.probe.consecConnecting++
		stateText := domain.FirstNonEmpty(strings.TrimSpace(st.ServerState), "Connecting")
		if w.probe.consecConnecting < slskdProbeMaxConnectingStrikes {
			snap.Connecting = true
			snap.Detail = stateText
			if w.probe.consecConnecting == 1 {
				log.Printf("WARN slskd probe: Soulseek state %q (connecting)", stateText)
			} else {
				log.Printf("DEBUG slskd probe: Soulseek state %q (connecting)", stateText)
			}
		} else {
			// Escalate to disconnected only after sustained connecting strikes.
			snap.Disconnected = true
			snap.BanReason = "slskd: disconnected from Soulseek (stuck in " + stateText + ")"
			snap.Detail = snap.BanReason
			log.Printf("ERROR slskd probe: %s", snap.BanReason)
		}
	case st.IsDisconnectedOrBanned():
		w.probe.consecConnecting = 0
		snap.Disconnected = true
		snap.BanReason = formatSlskdDisconnectedReason(st)
		snap.Detail = snap.BanReason
		log.Printf("ERROR slskd probe: %s", snap.BanReason)
	default:
		w.probe.consecConnecting = 0
		snap.Detail = st.ServerState
	}
	w.enrichSlskdSharesAndRelease(ctx, slskdCli, &snap)
	return snap
}

func formatSlskdDisconnectedReason(st slskd.ApplicationStatus) string {
	trimmed := strings.TrimSpace(st.ServerState)
	low := strings.ToLower(trimmed)
	var base string
	switch {
	case strings.Contains(low, "banned") || strings.Contains(low, "kicked") || strings.Contains(low, "flood"):
		base = "slskd: banned from Soulseek"
	case st.IsConnected && !st.IsLoggedIn:
		base = "slskd: connected to Soulseek server but not logged in"
	default:
		base = "slskd: disconnected from Soulseek"
	}
	if trimmed != "" {
		return base + " (" + trimmed + ")"
	}
	return base
}

func (w *Worker) reportSlskdBanOrDisconnect(err error) {
	if !slskd.IsBanOrLogoutError(err) {
		return
	}
	log.Printf("ERROR slskd Soulseek ban/disconnect detected — pausing searches: %v", err)
	w.mu.RLock()
	reg := w.health
	w.mu.RUnlock()
	if reg == nil {
		return
	}
	snap := reg.Slskd()
	snap.Configured = true
	snap.Disconnected = true
	snap.BanReason = "slskd: banned / disconnected from Soulseek (" + err.Error() + ")"
	snap.Detail = snap.BanReason
	snap.CheckedAt = time.Now().UTC()
	reg.Set("slskd", false, snap.BanReason)
	reg.SetSlskd(snap)
}

func (w *Worker) enrichSlskdSharesAndRelease(ctx context.Context, slskdCli SlskdClient, snap *domain.SlskdHealthSnapshot) {
	if shareProber, ok := slskdCli.(interface {
		GetShares(context.Context) (slskd.SharesSummary, error)
	}); ok {
		timeout := w.probe.timeout
		if timeout <= 0 {
			timeout = defaultSlskdProbeTimeout
		}
		sCtx, sCancel := context.WithTimeout(ctx, timeout)
		shares, err := shareProber.GetShares(sCtx)
		sCancel()
		if err == nil {
			snap.SharesLoaded = true
			snap.ShareCount = shares.ShareCount
			snap.SharedDirs = shares.TotalDirs
			snap.SharedFiles = shares.TotalFiles
			snap.NotSharing = shares.IsNotSharing()
		}
	}
	w.mu.RLock()
	rc := w.releaseChecker
	w.mu.RUnlock()
	if rc != nil && snap.Version != "" {
		rCtx, rCancel := context.WithTimeout(ctx, 5*time.Second)
		latest, ok := rc.LatestRelease(rCtx)
		rCancel()
		if ok && slskd.IsNewerVersion(snap.Version, latest) {
			snap.LatestVersion = latest
			snap.UpdateAvailable = true
		}
	}
}
