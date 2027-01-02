package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

const slskdBanCooldown = 30 * time.Minute

// JobKind constants for background worker tasks.
const (
	// JobKindArtistMonitor defines the JobKindArtistMonitor constant.
	JobKindArtistMonitor    = "artist_monitor"
	JobKindArtistSync       = "artist_sync"
	JobKindReleaseAcquire   = "release_acquire"
	JobKindRecordingAcquire = "recording_acquire"
	JobKindLibraryScan      = "library_scan"
	JobKindLibraryOrganize  = "library_organize"
	JobKindLyricsBackfill   = "lyrics_backfill"
	JobKindUpgradePass      = "upgrade_pass"
	JobKindReplayGainPass   = "replaygain_pass"
	JobKindImportListSync   = "import_list_sync"
	JobKindMetadataMatch    = "metadata_match"
	JobKindManualAlbumMatch = "manual_album_match"
	JobKindUploadExtract    = "upload_extract"
	JobKindUploadImport     = "upload_import"
	JobKindUploadMatch      = "upload_match"

	defaultLeaseDuration = 5 * time.Minute
	defaultBaseBackoff   = 30 * time.Second
	defaultMaxBackoff    = 1 * time.Hour
)

// Job represents Job data.
type Job struct {
	ID             int64
	Kind           string
	Payload        json.RawMessage
	Status         domain.JobStatus
	Attempts       int
	MaxAttempts    int
	RunAt          time.Time
	LeaseExpiresAt *time.Time
	LastError      string
}

// JobQueue represents JobQueue data.
type JobQueue interface {
	Enqueue(ctx context.Context, kind string, payload any, runAt time.Time) (int64, error)
	EnqueueIdempotent(ctx context.Context, kind string, payload any, entityField, entityMBID string, runAt time.Time) (int64, error)
	ClaimNext(ctx context.Context, leaseDuration time.Duration) (*Job, error)
	Complete(ctx context.Context, jobID int64) error
	Fail(ctx context.Context, jobID int64, jobErr error) error
	SweepExpiredLeases(ctx context.Context) (int64, error)
	IsQueuePaused(ctx context.Context) (bool, error)
	SetQueuePaused(ctx context.Context, paused bool) error
}

// LeaseExtender is optionally implemented by JobQueue backends that support extending active job leases.
type LeaseExtender interface {
	ExtendLease(ctx context.Context, jobID int64, leaseDuration time.Duration) error
}

// LaneClaimer is optionally implemented by JobQueue backends to claim jobs for a specific resource lane.
type LaneClaimer interface {
	ClaimNextByKinds(ctx context.Context, leaseDuration time.Duration, kinds []string) (*Job, error)
}

// JobDeferrer is optionally implemented by JobQueue backends to reschedule a job past an upstream cooldown without burning an attempt.
type JobDeferrer interface {
	Defer(ctx context.Context, jobID int64, runAt time.Time, reason string) error
}

// PermanentFailer is optionally implemented by JobQueue backends to mark a job failed without further retries.
type PermanentFailer interface {
	FailPermanent(ctx context.Context, jobID int64, jobErr error) error
}

// PostgresQueue represents PostgresQueue data.
type PostgresQueue struct {
	st          *store.Store
	baseBackoff time.Duration
	maxBackoff  time.Duration
	onEnqueue   func()
}

// SetOnEnqueue registers a callback invoked after a job is enqueued (e.g. Worker.Wake).
func (q *PostgresQueue) SetOnEnqueue(fn func()) {
	if q != nil {
		q.onEnqueue = fn
	}
}

// NewPostgresQueue performs NewPostgresQueue.
func NewPostgresQueue(st *store.Store) *PostgresQueue {
	return &PostgresQueue{
		st:          st,
		baseBackoff: defaultBaseBackoff,
		maxBackoff:  defaultMaxBackoff,
	}
}

// WithBackoff configures the base and maximum retry backoff durations.
func (q *PostgresQueue) WithBackoff(base, maxBackoff time.Duration) *PostgresQueue {
	if base > 0 {
		q.baseBackoff = base
	}
	if maxBackoff > 0 {
		q.maxBackoff = maxBackoff
	}
	return q
}

// ComputeBackoff returns an exponential backoff duration capped at maxBackoff.
func ComputeBackoff(attempts int, base, maxBackoff time.Duration) time.Duration {
	if base <= 0 {
		base = defaultBaseBackoff
	}
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxBackoff
	}
	shift := attempts - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 10 {
		shift = 10
	}
	d := base << shift
	if d > maxBackoff || d <= 0 {
		d = maxBackoff
	}
	// Add bounded +0..20% jitter to avoid thundering-herd retries.
	if jitterRange := d / 5; jitterRange > 0 {
		d += time.Duration(rand.Int64N(int64(jitterRange) + 1))
		if d > maxBackoff {
			d = maxBackoff
		}
	}
	return d
}

// IsQueuePaused implements IsQueuePaused.
func (q *PostgresQueue) IsQueuePaused(ctx context.Context) (bool, error) {
	if q.st == nil {
		return false, nil
	}
	return q.st.State().IsQueuePaused(ctx)
}

// SetQueuePaused implements SetQueuePaused.
func (q *PostgresQueue) SetQueuePaused(ctx context.Context, paused bool) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	return q.st.State().SetQueuePaused(ctx, paused)
}

// Enqueue implements Enqueue.
func (q *PostgresQueue) Enqueue(ctx context.Context, kind string, payload any, runAt time.Time) (int64, error) {
	if q.st == nil {
		return 0, fmt.Errorf("store is nil")
	}
	raw := []byte("{}")
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal job payload: %w", err)
		}
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	id, err := q.st.Jobs().Enqueue(ctx, kind, raw, runAt)
	if err == nil && id > 0 && q.onEnqueue != nil {
		q.onEnqueue()
	}
	return id, err
}

// EnqueueIdempotent avoids queueing duplicate pending/running jobs for the same entity MBID.
func (q *PostgresQueue) EnqueueIdempotent(ctx context.Context, kind string, payload any, entityField, entityMBID string, runAt time.Time) (int64, error) {
	if q.st == nil {
		return 0, fmt.Errorf("store is nil")
	}
	raw := []byte("{}")
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal job payload: %w", err)
		}
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	id, err := q.st.Jobs().EnqueueIdempotent(ctx, kind, raw, entityField, entityMBID, runAt)
	if err == nil && id > 0 && q.onEnqueue != nil {
		q.onEnqueue()
	}
	return id, err
}

// ClaimNext claims one due pending job inside a short FOR UPDATE SKIP LOCKED transaction.
func (q *PostgresQueue) ClaimNext(ctx context.Context, leaseDuration time.Duration) (*Job, error) {
	return q.ClaimNextByKinds(ctx, leaseDuration, nil)
}

// ClaimNextByKinds claims one due pending job matching kinds (or any kind when kinds is empty).
func (q *PostgresQueue) ClaimNextByKinds(ctx context.Context, leaseDuration time.Duration, kinds []string) (*Job, error) {
	if q.st == nil {
		return nil, fmt.Errorf("store is nil")
	}
	if leaseDuration <= 0 {
		leaseDuration = defaultLeaseDuration
	}
	row, ok, err := q.st.Jobs().ClaimNextByKinds(ctx, time.Now().UTC(), leaseDuration, kinds)
	if err != nil || !ok {
		return nil, err
	}
	return &Job{
		ID:             row.ID,
		Kind:           row.Kind,
		Payload:        row.Payload,
		Status:         domain.JobStatus(row.Status),
		Attempts:       row.Attempts,
		MaxAttempts:    row.MaxAttempts,
		RunAt:          row.RunAt,
		LeaseExpiresAt: row.LeaseExpiresAt,
		LastError:      row.LastError,
	}, nil
}

// ExtendLease extends the running lease of jobID.
func (q *PostgresQueue) ExtendLease(ctx context.Context, jobID int64, leaseDuration time.Duration) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	if leaseDuration <= 0 {
		leaseDuration = defaultLeaseDuration
	}
	return q.st.Jobs().ExtendLease(ctx, jobID, time.Now().UTC(), leaseDuration)
}

// Complete implements Complete.
func (q *PostgresQueue) Complete(ctx context.Context, jobID int64) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	return q.st.Jobs().Complete(ctx, jobID)
}

// Defer reschedules a job for runAt without counting the interruption as a failed attempt.
func (q *PostgresQueue) Defer(ctx context.Context, jobID int64, runAt time.Time, reason string) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	return q.st.Jobs().Defer(ctx, jobID, runAt, reason)
}

// FailPermanent marks a job failed immediately without scheduling another retry.
func (q *PostgresQueue) FailPermanent(ctx context.Context, jobID int64, jobErr error) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	errMsg := ""
	if jobErr != nil {
		errMsg = jobErr.Error()
	}
	return q.st.Jobs().FailPermanent(ctx, jobID, errMsg)
}

// Fail records a job error and either schedules an exponential-backoff retry or marks it failed.
func (q *PostgresQueue) Fail(ctx context.Context, jobID int64, jobErr error) error {
	if q.st == nil {
		return fmt.Errorf("store is nil")
	}
	errMsg := ""
	if jobErr != nil {
		errMsg = jobErr.Error()
	}
	return q.st.Jobs().FailWithBackoff(ctx, jobID, errMsg, func(attempts int) time.Time {
		delay := ComputeBackoff(attempts, q.baseBackoff, q.maxBackoff)
		if slskd.IsBanOrLogoutError(jobErr) && delay < slskdBanCooldown {
			delay = slskdBanCooldown
		}
		if errors.Is(jobErr, ErrNoMatchingRelease) && delay < noMatchRetryBackoff {
			delay = noMatchRetryBackoff
		}
		return time.Now().UTC().Add(delay)
	})
}

// SweepExpiredLeases resets running jobs whose lease_expires_at has passed.
func (q *PostgresQueue) SweepExpiredLeases(ctx context.Context) (int64, error) {
	if q.st == nil {
		return 0, fmt.Errorf("store is nil")
	}
	return q.st.Jobs().SweepExpiredLeasesWithDelay(ctx, time.Now().UTC(), q.baseBackoff)
}
