package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// JobRow represents a row in the jobs table.
type JobRow struct {
	ID             int64
	Kind           string
	Payload        json.RawMessage
	Status         string
	Attempts       int
	MaxAttempts    int
	RunAt          time.Time
	LeaseExpiresAt *time.Time
	LastError      string
	UpdatedAt      time.Time
}

// JobRepo encapsulates background job queue SQL operations.
type JobRepo interface {
	Enqueue(ctx context.Context, kind string, payload []byte, runAt time.Time) (int64, error)
	EnqueueIdempotent(ctx context.Context, kind string, payload []byte, entityField, entityMBID string, runAt time.Time) (int64, error)
	ClaimNext(ctx context.Context, now time.Time, leaseDuration time.Duration) (JobRow, bool, error)
	ClaimNextByKinds(ctx context.Context, now time.Time, leaseDuration time.Duration, kinds []string) (JobRow, bool, error)
	ExtendLease(ctx context.Context, jobID int64, now time.Time, leaseDuration time.Duration) error
	Complete(ctx context.Context, jobID int64) error
	Fail(ctx context.Context, jobID int64, errMsg string, retryAt time.Time) error
	FailPermanent(ctx context.Context, jobID int64, errMsg string) error
	FailWithBackoff(ctx context.Context, jobID int64, errMsg string, computeRetry func(attempts int) time.Time) error
	Defer(ctx context.Context, jobID int64, runAt time.Time, errMsg string) error
	SweepExpiredLeases(ctx context.Context, now time.Time) (int64, error)
	SweepExpiredLeasesWithDelay(ctx context.Context, now time.Time, retryDelay time.Duration) (int64, error)
	CountPending(ctx context.Context) (int, error)
	CountFailed(ctx context.Context) (int, error)
	CountStale(ctx context.Context) (int, error)
	CountJobHealth(ctx context.Context) (active, failed, stale int, err error)
	GetLatestByKind(ctx context.Context, kind string) (JobRow, bool, error)
	ListRecent(ctx context.Context, limit int) ([]JobRow, error)
	ListFailedOrStale(ctx context.Context, limit int) ([]JobRow, error)
	CountFailedOrStale(ctx context.Context) (int, error)
	ListFailedOrStalePage(ctx context.Context, limit, offset int) ([]JobRow, error)
	ClearCompletedAndFailed(ctx context.Context) (int64, error)
	RetryFailedOrStale(ctx context.Context) (int64, error)
	ClearFailedOrStale(ctx context.Context) (int64, error)
	RetryFailed(ctx context.Context) (int64, error)
	RetryJob(ctx context.Context, jobID int64) error
	DismissJob(ctx context.Context, jobID int64) error
	PruneCompleted(ctx context.Context, maxAge time.Duration) (int64, error)
}

type pgJobRepo struct{ db dbConn }

func (r *pgJobRepo) Enqueue(ctx context.Context, kind string, payload []byte, runAt time.Time) (int64, error) {
	if r.db == nil {
		return 0, fmt.Errorf("store is nil")
	}
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO jobs (kind, payload, status, run_at)
		VALUES ($1, $2::jsonb, 'pending', $3)
		RETURNING id`, kind, string(payload), runAt).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("enqueue job %s: %w", kind, err)
	}
	return id, nil
}

func (r *pgJobRepo) EnqueueIdempotent(ctx context.Context, kind string, payload []byte, entityField, entityMBID string, runAt time.Time) (int64, error) {
	if r.db == nil {
		return 0, fmt.Errorf("store is nil")
	}
	if entityField == "" || entityMBID == "" {
		return r.Enqueue(ctx, kind, payload, runAt)
	}
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	var id int64
	err := runConnTx(ctx, r.db, "enqueue idempotent "+kind, func(tx dbConn) error {
		if _, lErr := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, kind, entityField+":"+entityMBID); lErr != nil {
			return fmt.Errorf("advisory lock: %w", lErr)
		}
		var existingID int64
		qErr := tx.QueryRowContext(ctx, `
			SELECT id FROM jobs
			WHERE kind = $1
			  AND status IN ('pending', 'running')
			  AND payload->>$2 = $3
			ORDER BY id ASC
			LIMIT 1`, kind, entityField, entityMBID).Scan(&existingID)
		if qErr == nil {
			id = existingID
			return nil
		}
		if !errors.Is(qErr, sql.ErrNoRows) {
			return fmt.Errorf("check existing job %s: %w", kind, qErr)
		}
		return tx.QueryRowContext(ctx, `
			INSERT INTO jobs (kind, payload, status, run_at)
			VALUES ($1, $2::jsonb, 'pending', $3)
			RETURNING id`, kind, string(payload), runAt).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("enqueue idempotent %s: %w", kind, err)
	}
	return id, nil
}

func (r *pgJobRepo) ClaimNext(ctx context.Context, now time.Time, leaseDuration time.Duration) (JobRow, bool, error) {
	return r.ClaimNextByKinds(ctx, now, leaseDuration, nil)
}

func (r *pgJobRepo) ClaimNextByKinds(ctx context.Context, now time.Time, leaseDuration time.Duration, kinds []string) (JobRow, bool, error) {
	if r.db == nil {
		return JobRow{}, false, nil
	}
	leaseUntil := now.Add(leaseDuration)
	var job JobRow
	err := runConnTx(ctx, r.db, "claim job", func(tx dbConn) error {
		var lease sql.NullTime
		var lastErr sql.NullString
		var query string
		var args []any
		if len(kinds) > 0 {
			query = `
			WITH next_job AS (
				SELECT id
				FROM jobs
				WHERE status = 'pending' AND run_at <= $1 AND kind = ANY($3)
				ORDER BY
					CASE
						WHEN kind IN ('release_acquire', 'recording_acquire', 'artist_monitor', 'library_scan', 'metadata_match', 'manual_album_match', 'library_organize', 'replaygain_pass', 'import_list_sync')
						     AND (payload->>'source' = 'manual' OR payload->>'origin' = 'manual' OR payload->>'manual' = 'true')
						     AND COALESCE(last_error, '') = ''
						THEN 0
						ELSE 1
					END ASC,
					run_at ASC,
					id ASC
				FOR UPDATE SKIP LOCKED
				LIMIT 1
			)
			UPDATE jobs j
			SET status = 'running',
			    attempts = j.attempts + 1,
			    lease_expires_at = $2,
			    updated_at = NOW()
			FROM next_job
			WHERE j.id = next_job.id
			RETURNING j.id, j.kind, j.payload, j.status, j.attempts, j.max_attempts, j.run_at, j.lease_expires_at, j.last_error`
			args = []any{now, leaseUntil, pq.Array(kinds)}
		} else {
			query = `
			WITH next_job AS (
				SELECT id
				FROM jobs
				WHERE status = 'pending' AND run_at <= $1
				ORDER BY
					CASE
						WHEN kind IN ('release_acquire', 'recording_acquire', 'artist_monitor', 'library_scan', 'metadata_match', 'manual_album_match', 'library_organize', 'replaygain_pass', 'import_list_sync')
						     AND (payload->>'source' = 'manual' OR payload->>'origin' = 'manual' OR payload->>'manual' = 'true')
						     AND COALESCE(last_error, '') = ''
						THEN 0
						ELSE 1
					END ASC,
					run_at ASC,
					id ASC
				FOR UPDATE SKIP LOCKED
				LIMIT 1
			)
			UPDATE jobs j
			SET status = 'running',
			    attempts = j.attempts + 1,
			    lease_expires_at = $2,
			    updated_at = NOW()
			FROM next_job
			WHERE j.id = next_job.id
			RETURNING j.id, j.kind, j.payload, j.status, j.attempts, j.max_attempts, j.run_at, j.lease_expires_at, j.last_error`
			args = []any{now, leaseUntil}
		}
		err := tx.QueryRowContext(ctx, query, args...).Scan(
			&job.ID, &job.Kind, &job.Payload, &job.Status,
			&job.Attempts, &job.MaxAttempts, &job.RunAt, &lease, &lastErr,
		)
		if err != nil {
			return fmt.Errorf("scan job: %w", err)
		}
		if lease.Valid {
			t := lease.Time
			job.LeaseExpiresAt = &t
		}
		if lastErr.Valid {
			job.LastError = lastErr.String
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return JobRow{}, false, nil
	}
	if err != nil {
		return JobRow{}, false, fmt.Errorf("claim job: %w", err)
	}
	return job, true, nil
}

func (r *pgJobRepo) ExtendLease(ctx context.Context, jobID int64, now time.Time, leaseDuration time.Duration) error {
	if r.db == nil {
		return nil
	}
	if leaseDuration <= 0 {
		leaseDuration = 5 * time.Minute
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET lease_expires_at = $2, updated_at = NOW()
		WHERE id = $1 AND status = 'running'`, jobID, now.Add(leaseDuration))
	if err != nil {
		return fmt.Errorf("extend job lease: %w", err)
	}
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		return fmt.Errorf("extend job lease %d: %w", jobID, ErrNotFound)
	}
	return nil
}

func (r *pgJobRepo) Complete(ctx context.Context, jobID int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'completed', lease_expires_at = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'running'`, jobID)
	if err != nil {
		return fmt.Errorf("complete job: %w", err)
	}
	return nil
}

func (r *pgJobRepo) FailPermanent(ctx context.Context, jobID int64, errMsg string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'failed',
		    lease_expires_at = NULL,
		    last_error = $2,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'running'`, jobID, errMsg)
	if err != nil {
		return fmt.Errorf("fail job permanently: %w", err)
	}
	return nil
}

func (r *pgJobRepo) Fail(ctx context.Context, jobID int64, errMsg string, retryAt time.Time) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'pending' END,
		    lease_expires_at = NULL,
		    run_at = CASE WHEN attempts >= max_attempts THEN run_at ELSE $2 END,
		    last_error = $3,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'running'`, jobID, retryAt, errMsg)
	if err != nil {
		return fmt.Errorf("fail job: %w", err)
	}
	return nil
}

func (r *pgJobRepo) SweepExpiredLeases(ctx context.Context, now time.Time) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'pending' END,
		    lease_expires_at = NULL,
		    last_error = COALESCE(NULLIF(last_error, ''), 'lease expired'),
		    updated_at = NOW()
		WHERE status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < $1`, now)
	if err != nil {
		return 0, fmt.Errorf("requeue failed jobs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) PruneCompleted(ctx context.Context, maxAge time.Duration) (int64, error) {
	if r.db == nil || maxAge <= 0 {
		return 0, nil
	}
	now := time.Now().UTC()
	cutoff := now.Add(-maxAge)
	failedCutoff := now.Add(-90 * 24 * time.Hour)
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM jobs
		WHERE (status = 'completed' AND updated_at < $1)
		   OR (status = 'failed' AND updated_at < $2)`, cutoff, failedCutoff)
	if err != nil {
		return 0, fmt.Errorf("prune completed jobs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) FailWithBackoff(ctx context.Context, jobID int64, errMsg string, computeRetry func(attempts int) time.Time) error {
	if r.db == nil {
		return fmt.Errorf("store is nil")
	}
	return runConnTx(ctx, r.db, "fail tx", func(tx dbConn) error {
		var attempts, maxAttempts int
		err := tx.QueryRowContext(ctx, `SELECT attempts, max_attempts FROM jobs WHERE id = $1 AND status = 'running' FOR UPDATE`, jobID).Scan(&attempts, &maxAttempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("load job %d attempts: %w", jobID, err)
		}
		if attempts < maxAttempts {
			nextRun := computeRetry(attempts)
			if _, err := tx.ExecContext(ctx, `
				UPDATE jobs
				SET status = 'pending', lease_expires_at = NULL, run_at = $1, last_error = $2, updated_at = NOW()
				WHERE id = $3 AND status = 'running'`, nextRun, errMsg, jobID); err != nil {
				return fmt.Errorf("requeue job %d: %w", jobID, err)
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = 'failed', lease_expires_at = NULL, last_error = $1, updated_at = NOW()
			WHERE id = $2 AND status = 'running'`, errMsg, jobID); err != nil {
			return fmt.Errorf("fail job %d: %w", jobID, err)
		}
		return nil
	})
}

func (r *pgJobRepo) Defer(ctx context.Context, jobID int64, runAt time.Time, errMsg string) error {
	if r.db == nil {
		return fmt.Errorf("store is nil")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'pending',
		    attempts = GREATEST(0, attempts - 1),
		    lease_expires_at = NULL,
		    run_at = $1,
		    last_error = $2,
		    updated_at = NOW()
		WHERE id = $3 AND status = 'running'`, runAt.UTC(), errMsg, jobID)
	if err != nil {
		return fmt.Errorf("defer job %d: %w", jobID, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("defer job %d: %w", jobID, ErrNotFound)
	}
	return nil
}

func (r *pgJobRepo) SweepExpiredLeasesWithDelay(ctx context.Context, now time.Time, retryDelay time.Duration) (int64, error) {
	if r.db == nil {
		return 0, fmt.Errorf("store is nil")
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = CASE WHEN attempts < max_attempts THEN 'pending' ELSE 'failed' END,
		    lease_expires_at = NULL,
		    run_at = CASE WHEN attempts < max_attempts THEN $1 + ($2 * INTERVAL '1 millisecond') ELSE run_at END,
		    last_error = CASE WHEN attempts < max_attempts THEN 'lease expired' ELSE 'lease expired after max attempts' END,
		    updated_at = NOW()
		WHERE status = 'running'
		  AND lease_expires_at IS NOT NULL
		  AND lease_expires_at < $1`, now, retryDelay.Milliseconds())
	if err != nil {
		return 0, fmt.Errorf("sweep expired leases: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) CountPending(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status IN ('pending', 'running')`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count pending jobs: %w", err)
	}
	return n, nil
}

func (r *pgJobRepo) CountFailed(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status = 'failed'`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count failed jobs: %w", err)
	}
	return n, nil
}

func (r *pgJobRepo) GetLatestByKind(ctx context.Context, kind string) (JobRow, bool, error) {
	if r.db == nil || kind == "" {
		return JobRow{}, false, nil
	}
	var j JobRow
	var lease sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT id, kind, status, attempts, max_attempts, run_at, lease_expires_at, COALESCE(last_error, ''), updated_at
		FROM jobs
		WHERE kind = $1
		ORDER BY CASE WHEN status = 'running' THEN 0 WHEN status = 'pending' THEN 1 ELSE 2 END, id DESC
		LIMIT 1`, kind).Scan(&j.ID, &j.Kind, &j.Status, &j.Attempts, &j.MaxAttempts, &j.RunAt, &lease, &j.LastError, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return JobRow{}, false, nil
	}
	if err != nil {
		return JobRow{}, false, fmt.Errorf("get latest job %s: %w", kind, err)
	}
	if lease.Valid {
		t := lease.Time
		j.LeaseExpiresAt = &t
	}
	return j, true, nil
}

func (r *pgJobRepo) ListRecent(ctx context.Context, limit int) ([]JobRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, kind, status, attempts, max_attempts, COALESCE(last_error, ''), updated_at
		FROM jobs
		ORDER BY id DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent jobs: %w", err)
	}
	defer rows.Close()
	var out []JobRow
	for rows.Next() {
		var j JobRow
		if err := rows.Scan(&j.ID, &j.Kind, &j.Status, &j.Attempts, &j.MaxAttempts, &j.LastError, &j.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan job row: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent jobs: %w", err)
	}
	return out, nil
}

func (r *pgJobRepo) ClearCompletedAndFailed(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM jobs WHERE status IN ('completed', 'failed')`)
	if err != nil {
		return 0, fmt.Errorf("prune old jobs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) RetryFailed(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'pending', attempts = 0, run_at = NOW(), last_error = NULL, updated_at = NOW()
		WHERE status = 'failed'`)
	if err != nil {
		return 0, fmt.Errorf("fail stuck jobs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) RetryFailedOrStale(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'pending',
		    attempts = 0,
		    lease_expires_at = NULL,
		    run_at = NOW(),
		    last_error = NULL,
		    updated_at = NOW()
		WHERE status = 'failed'
		   OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW())`)
	if err != nil {
		return 0, fmt.Errorf("retry failed or stale jobs: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgJobRepo) CountStale(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE status = 'running' AND lease_expires_at < NOW()`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("fail stuck jobs: %w", err)
	}
	return n, nil
}

func (r *pgJobRepo) CountJobHealth(ctx context.Context) (active, failed, stale int, err error) {
	if r.db == nil {
		return 0, 0, 0, nil
	}
	err = r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE status IN ('pending', 'running')),
		       COUNT(*) FILTER (WHERE status = 'failed'),
		       COUNT(*) FILTER (WHERE status = 'running' AND lease_expires_at < NOW())
		FROM jobs`).Scan(&active, &failed, &stale)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("CountJobHealth: %w", err)
	}
	return active, failed, stale, nil
}

func (r *pgJobRepo) CountFailedOrStale(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM jobs
		WHERE status = 'failed' OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW())`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count failed or stale jobs: %w", err)
	}
	return n, nil
}

func (r *pgJobRepo) ListFailedOrStale(ctx context.Context, limit int) ([]JobRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return r.ListFailedOrStalePage(ctx, limit, 0)
}

func (r *pgJobRepo) ListFailedOrStalePage(ctx context.Context, limit, offset int) ([]JobRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, kind, COALESCE(payload, '{}'::jsonb), status, attempts, max_attempts, run_at, lease_expires_at, COALESCE(last_error, ''), updated_at
		FROM jobs
		WHERE status = 'failed' OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW())
		ORDER BY updated_at DESC, id DESC
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list failed or stale jobs: %w", err)
	}
	defer rows.Close()
	var out []JobRow
	for rows.Next() {
		var j JobRow
		var lease sql.NullTime
		if err := rows.Scan(&j.ID, &j.Kind, &j.Payload, &j.Status, &j.Attempts, &j.MaxAttempts, &j.RunAt, &lease, &j.LastError, &j.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan failed/stale job row: %w", err)
		}
		if lease.Valid {
			t := lease.Time
			j.LeaseExpiresAt = &t
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate failed/stale jobs: %w", err)
	}
	return out, nil
}

func (r *pgJobRepo) RetryJob(ctx context.Context, jobID int64) error {
	if r.db == nil {
		return nil
	}
	return runConnTx(ctx, r.db, "retry job tx", func(tx dbConn) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE jobs
			SET status = 'pending', attempts = 0, lease_expires_at = NULL, run_at = NOW(), last_error = NULL, updated_at = NOW()
			WHERE id = $1 AND (status = 'failed' OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()))`, jobID)
		if err != nil {
			return fmt.Errorf("retry job %d: %w", jobID, err)
		}
		return nil
	})
}

func (r *pgJobRepo) DismissJob(ctx context.Context, jobID int64) error {
	if r.db == nil {
		return nil
	}
	return runConnTx(ctx, r.db, "dismiss job tx", func(tx dbConn) error {
		_, err := tx.ExecContext(ctx, `
			DELETE FROM jobs
			WHERE id = $1 AND (status = 'failed' OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW()))`, jobID)
		if err != nil {
			return fmt.Errorf("dismiss job %d: %w", jobID, err)
		}
		return nil
	})
}

func (r *pgJobRepo) ClearFailedOrStale(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	var deleted int64
	err := runConnTx(ctx, r.db, "clear failed or stale jobs tx", func(tx dbConn) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM jobs
			WHERE status = 'failed' OR (status = 'running' AND lease_expires_at IS NOT NULL AND lease_expires_at < NOW())`)
		if err != nil {
			return fmt.Errorf("clear failed or stale jobs: %w", err)
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}
