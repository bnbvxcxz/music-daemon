package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

func (r *pgWantedRepo) UpdateWantedStatus(ctx context.Context, id int64, status domain.WantedStatus, lastErr string) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	if status == "" {
		_, err := r.db.ExecContext(ctx, `
			UPDATE wanted_items
			SET last_error = NULLIF($2, ''), updated_at = NOW()
			WHERE id = $1`, id, lastErr)
		if err != nil {
			return fmt.Errorf("UpdateWantedStatus: %w", err)
		}
		return nil
	}
	allowed := domain.AllowedPriorWantedStatuses(status)
	if len(allowed) == 0 {
		return fmt.Errorf("UpdateWantedStatus: invalid target status %q", status)
	}
	allowedStr := make([]string, len(allowed))
	for i, s := range allowed {
		allowedStr[i] = string(s)
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = $2, last_error = NULLIF($3, ''), updated_at = NOW()
		WHERE id = $1 AND status = ANY($4)`, id, string(status), lastErr, pq.Array(allowedStr))
	if err != nil {
		return fmt.Errorf("UpdateWantedStatus: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) UpdateWantedSearch(ctx context.Context, id int64, searchID, username string) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET slskd_search_id = $2, slskd_username = $3, updated_at = NOW()
		WHERE id = $1`, id, searchID, username)
	if err != nil {
		return fmt.Errorf("UpdateWantedSearch: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) UpdateWantedStaged(ctx context.Context, id int64, stagedPath string) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'staged', staged_path = $2, updated_at = NOW()
		WHERE id = $1`, id, stagedPath)
	if err != nil {
		return fmt.Errorf("UpdateWantedStaged: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) AppendWantedFailedPeer(ctx context.Context, id int64, peer string) error {
	if r.db == nil || id <= 0 || strings.TrimSpace(peer) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET failed_peers = array_append(failed_peers, $2), updated_at = NOW()
		WHERE id = $1`, id, strings.TrimSpace(peer))
	if err != nil {
		return fmt.Errorf("AppendWantedFailedPeer: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) DeleteWanted(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM wanted_items WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("DeleteWanted: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) ClearWantedByStatuses(ctx context.Context, statuses []string) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	var res sql.Result
	var err error
	if len(statuses) == 0 {
		res, err = r.db.ExecContext(ctx, `DELETE FROM wanted_items`)
	} else {
		res, err = r.db.ExecContext(ctx, `DELETE FROM wanted_items WHERE status = ANY($1)`, pq.Array(statuses))
	}
	if err != nil {
		return 0, fmt.Errorf("ClearWantedByStatuses: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteInvalidFailedWanted removes failed wanted rows whose last_error indicates
// the permanently invalid missing-MBID state ("release_mbid or release_group_mbid required"),
// preserving valid failed grabs such as "No Match" or transient peer errors.
func (r *pgWantedRepo) DeleteInvalidFailedWanted(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM wanted_items
		WHERE status = 'failed'
		  AND LOWER(COALESCE(last_error, '')) LIKE '%release_mbid or release_group_mbid required%'`)
	if err != nil {
		return 0, fmt.Errorf("DeleteInvalidFailedWanted: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) (string, string, error) {
	if r.db == nil {
		return "", "", fmt.Errorf("store is nil")
	}
	var artist, title string
	err := r.db.QueryRowContext(ctx, `
		UPDATE wanted_items
		SET release_mbid = $1,
		    status = 'pending',
		    last_error = NULL,
		    slskd_username = NULL,
		    staged_path = NULL,
		    failed_peers = '{}',
		    updated_at = NOW()
		WHERE id = $2
		RETURNING artist_name, title`, releaseMBID, wantedID).Scan(&artist, &title)
	if err != nil {
		return artist, title, fmt.Errorf("OverrideReleaseMBID: %w", err)
	}
	return artist, title, nil
}

func (r *pgWantedRepo) BlacklistPeerAndRetry(ctx context.Context, wantedID int64) (BlacklistRetryResult, error) {
	if r.db == nil {
		return BlacklistRetryResult{}, fmt.Errorf("store is nil")
	}
	var res BlacklistRetryResult
	err := r.db.QueryRowContext(ctx, `
		UPDATE wanted_items
		SET failed_peers = CASE WHEN slskd_username IS NOT NULL AND slskd_username <> '' AND NOT (slskd_username = ANY(failed_peers))
		                        THEN array_append(failed_peers, slskd_username)
		                        ELSE failed_peers END,
		    slskd_username = NULL,
		    status = 'pending',
		    last_error = NULL,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING kind, COALESCE(release_mbid::text, ''), COALESCE(release_group_mbid::text, ''), COALESCE(recording_mbid::text, ''), artist_name, title`,
		wantedID,
	).Scan(&res.Kind, &res.ReleaseMBID, &res.ReleaseGroupMBID, &res.RecordingMBID, &res.Artist, &res.Title)
	if err != nil {
		return res, fmt.Errorf("BlacklistPeerAndRetry: %w", err)
	}
	return res, nil
}

func (r *pgWantedRepo) ResetRecordingForYtdlp(ctx context.Context, wantedID int64) (YtdlpResetResult, error) {
	if r.db == nil {
		return YtdlpResetResult{}, fmt.Errorf("store is nil")
	}
	var res YtdlpResetResult
	err := r.db.QueryRowContext(ctx, `
		UPDATE wanted_items
		SET status = 'pending', last_error = NULL, updated_at = NOW()
		WHERE id = $1 AND kind = 'recording'
		RETURNING COALESCE(recording_mbid::text, ''), artist_name, title`,
		wantedID,
	).Scan(&res.RecordingMBID, &res.Artist, &res.Title)
	if err != nil {
		return res, fmt.Errorf("ResetRecordingForYtdlp: %w", err)
	}
	return res, nil
}

func (r *pgWantedRepo) ResetWantedFailedToPending(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'pending', last_error = NULL, updated_at = NOW()
		WHERE id = $1 AND status = 'failed'`, id)
	if err != nil {
		return fmt.Errorf("ResetWantedFailedToPending: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) UpdateWantedReleaseMBID(ctx context.Context, id int64, releaseMBID string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE wanted_items SET release_mbid = $1::uuid, updated_at = NOW() WHERE id = $2`, releaseMBID, id)
	if err != nil {
		return fmt.Errorf("UpdateWantedReleaseMBID: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) IsSourceRejected(ctx context.Context, sourceKey string, now time.Time) (bool, error) {
	if r.db == nil || strings.TrimSpace(sourceKey) == "" {
		return false, nil
	}
	var until time.Time
	var explicit bool
	err := r.db.QueryRowContext(ctx, `SELECT cooldown_until, explicit FROM rejected_sources WHERE source_key = $1`, sourceKey).Scan(&until, &explicit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("IsSourceRejected: %w", err)
	}
	return explicit || now.Before(until), nil
}

func (r *pgWantedRepo) RecordRejectedSource(ctx context.Context, sourceKey, kind, reason string, until time.Time, explicit bool) error {
	if r.db == nil || strings.TrimSpace(sourceKey) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO rejected_sources (source_key, kind, reason, cooldown_until, explicit, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (source_key) DO UPDATE SET
			kind = EXCLUDED.kind,
			reason = CASE WHEN rejected_sources.explicit AND NOT EXCLUDED.explicit THEN rejected_sources.reason ELSE EXCLUDED.reason END,
			cooldown_until = CASE WHEN rejected_sources.explicit AND NOT EXCLUDED.explicit THEN GREATEST(rejected_sources.cooldown_until, EXCLUDED.cooldown_until) ELSE EXCLUDED.cooldown_until END,
			explicit = rejected_sources.explicit OR EXCLUDED.explicit,
			updated_at = NOW()`,
		sourceKey, kind, reason, until, explicit)
	if err != nil {
		return fmt.Errorf("RecordRejectedSource: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) PruneExpiredRejectedSources(ctx context.Context, now time.Time) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM rejected_sources WHERE cooldown_until <= $1 AND NOT explicit`, now)
	if err != nil {
		return 0, fmt.Errorf("prune expired rejected_sources: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) ClearAutoRejectedSources(ctx context.Context) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM rejected_sources WHERE NOT explicit`)
	if err != nil {
		return fmt.Errorf("ClearAutoRejectedSources: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) RecordPeerSuccess(ctx context.Context, username string) error {
	u := strings.TrimSpace(username)
	if r.db == nil || u == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO slskd_peer_reputation (username, success_count, failure_count, cooldown_step, cooldown_until, last_error, updated_at)
		VALUES ($1, 1, 0, 0, NULL, NULL, NOW())
		ON CONFLICT (username) DO UPDATE SET
			success_count = slskd_peer_reputation.success_count + 1,
			failure_count = GREATEST(0, slskd_peer_reputation.failure_count - 1),
			cooldown_step = 0,
			cooldown_until = NULL,
			last_error = NULL,
			updated_at = NOW()`, u)
	if err != nil {
		return fmt.Errorf("RecordPeerSuccess: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) RecordPeerFailureStep(ctx context.Context, username string, quarantined bool, lastErr string) (int, error) {
	u := strings.TrimSpace(username)
	if r.db == nil || u == "" {
		return 0, nil
	}
	failInc, quarInc := 1, 0
	if quarantined {
		failInc, quarInc = 0, 1
	}
	var step int
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO slskd_peer_reputation (username, failure_count, quarantine_count, cooldown_step, last_error, updated_at)
		VALUES ($1, $2, $3, 1, NULLIF($4, ''), NOW())
		ON CONFLICT (username) DO UPDATE SET
			failure_count = slskd_peer_reputation.failure_count + $2,
			quarantine_count = slskd_peer_reputation.quarantine_count + $3,
			cooldown_step = slskd_peer_reputation.cooldown_step + 1,
			last_error = NULLIF($4, ''),
			updated_at = NOW()
		RETURNING cooldown_step`,
		u, failInc, quarInc, lastErr).Scan(&step)
	if err != nil {
		return step, fmt.Errorf("RecordPeerFailureStep: %w", err)
	}
	return step, nil
}

func (r *pgWantedRepo) SetPeerCooldown(ctx context.Context, username string, until time.Time) error {
	if r.db == nil || strings.TrimSpace(username) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE slskd_peer_reputation SET cooldown_until = $1, updated_at = NOW() WHERE username = $2`,
		until, strings.TrimSpace(username))
	if err != nil {
		return fmt.Errorf("SetPeerCooldown: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) PruneExpiredPeerCooldowns(ctx context.Context, now time.Time) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE slskd_peer_reputation
		SET cooldown_until = NULL, updated_at = NOW()
		WHERE cooldown_until IS NOT NULL AND cooldown_until <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("PruneExpiredPeerCooldowns: %w", err)
	}
	n, _ := res.RowsAffected()
	staleCutoff := now.Add(-180 * 24 * time.Hour)
	delRes, err := r.db.ExecContext(ctx, `
		DELETE FROM slskd_peer_reputation
		WHERE cooldown_until IS NULL AND updated_at < $1`, staleCutoff)
	if err != nil {
		return n, fmt.Errorf("PruneExpiredPeerCooldowns delete stale: %w", err)
	}
	delN, _ := delRes.RowsAffected()
	return n + delN, nil
}

func (r *pgWantedRepo) ListCooldownPeers(ctx context.Context) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT username FROM slskd_peer_reputation
		WHERE cooldown_until IS NOT NULL AND cooldown_until > NOW()`)
	if err != nil {
		return nil, fmt.Errorf("ListCooldownPeers: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if rows.Scan(&u) == nil && u != "" {
			out = append(out, u)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListCooldownPeers: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) ListPeerReputations(ctx context.Context, limit int) ([]PeerRepRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT username, success_count, failure_count, quarantine_count, COALESCE(last_error, ''), cooldown_until, updated_at
		FROM slskd_peer_reputation
		ORDER BY updated_at DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("ListPeerReputations: %w", err)
	}
	defer rows.Close()
	var out []PeerRepRow
	for rows.Next() {
		var p PeerRepRow
		var cd sql.NullTime
		if err := rows.Scan(&p.Username, &p.SuccessCount, &p.FailureCount, &p.QuarantineCount, &p.LastError, &cd, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan wanted item: %w", err)
		}
		if cd.Valid {
			t := cd.Time
			p.CooldownUntil = &t
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListPeerReputations: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) ScheduleWantedRetry(ctx context.Context, id int64, lastErr string, nextRetry time.Time, maxRetries int) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	if maxRetries <= 0 {
		maxRetries = 3
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET retry_count = retry_count + 1,
		    status = CASE WHEN retry_count + 1 >= $2 THEN 'failed' ELSE 'pending' END,
		    next_retry_at = CASE WHEN retry_count + 1 >= $2 THEN NULL::timestamptz ELSE $3::timestamptz END,
		    last_error = $4,
		    updated_at = NOW()
		WHERE id = $1`, id, maxRetries, nextRetry, lastErr)
	if err != nil {
		return fmt.Errorf("ScheduleWantedRetry: %w", err)
	}
	return nil
}
