package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

func (r *pgWantedRepo) CountWantedFailed(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE status = 'failed'`).Scan(&n)
	if err != nil {
		return n, fmt.Errorf("CountWantedFailed: %w", err)
	}
	return n, nil
}

func (r *pgWantedRepo) CountStagedWanted(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE status = 'staged'`).Scan(&n)
	if err != nil {
		return n, fmt.Errorf("CountStagedWanted: %w", err)
	}
	return n, nil
}

func (r *pgWantedRepo) CountActiveWanted(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	term := pq.Array(domain.WantedStatusStrings(domain.WantedTerminalStatuses))
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE NOT (status = ANY($1))`, term).Scan(&n)
	if err != nil {
		return n, fmt.Errorf("CountActiveWanted: %w", err)
	}
	return n, nil
}

func (r *pgWantedRepo) CountWantedActivity(ctx context.Context, filter string) (queueCount, historyCount int, err error) {
	if r.db == nil {
		return 0, 0, nil
	}
	term := pq.Array(domain.WantedStatusStrings(domain.WantedTerminalStatuses))
	fl := strings.ToLower(strings.TrimSpace(filter))
	notPruned := `NOT (status = 'canceled' AND COALESCE(last_error, '') LIKE 'pruned:%')`
	if fl == "" {
		err = r.db.QueryRowContext(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE NOT (status = ANY($1))),
				COUNT(*) FILTER (WHERE status = ANY($1) AND `+notPruned+`)
			FROM wanted_items`, term).Scan(&queueCount, &historyCount)
	} else {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		pat := "%" + esc.Replace(fl) + "%"
		err = r.db.QueryRowContext(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE NOT (status = ANY($2))),
				COUNT(*) FILTER (WHERE status = ANY($2) AND `+notPruned+`)
			FROM wanted_items
			WHERE LOWER(COALESCE(artist_name, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(title, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(last_error, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(status, '')) LIKE $1 ESCAPE '\'`, pat, term).Scan(&queueCount, &historyCount)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("CountWantedActivity: %w", err)
	}
	return queueCount, historyCount, nil
}

func (r *pgWantedRepo) ListWantedActivity(ctx context.Context, history bool, filter string, limit int) ([]WantedRow, error) {
	if limit <= 0 {
		limit = 200
	}
	term := pq.Array(domain.WantedStatusStrings(domain.WantedTerminalStatuses))
	statusCond := `NOT (status = ANY($1))`
	if history {
		statusCond = `status = ANY($1) AND NOT (status = 'canceled' AND COALESCE(last_error, '') LIKE 'pruned:%')`
	}
	fl := strings.ToLower(strings.TrimSpace(filter))
	if fl == "" {
		return r.queryWanted(ctx, "ListWantedActivity", `WHERE `+statusCond+` ORDER BY id DESC LIMIT $2`, term, limit)
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	pat := "%" + esc.Replace(fl) + "%"
	return r.queryWanted(ctx, "ListWantedActivity", `
		WHERE `+statusCond+`
		  AND (
			LOWER(COALESCE(artist_name, '')) LIKE $2 ESCAPE '\'
			OR LOWER(COALESCE(title, '')) LIKE $2 ESCAPE '\'
			OR LOWER(COALESCE(last_error, '')) LIKE $2 ESCAPE '\'
			OR LOWER(COALESCE(status, '')) LIKE $2 ESCAPE '\'
		  )
		ORDER BY id DESC LIMIT $3`, term, pat, limit)
}

func (r *pgWantedRepo) CountWantedHealth(ctx context.Context) (active, failed, staged int, err error) {
	if r.db == nil {
		return 0, 0, 0, nil
	}
	err = r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE status IN ('pending','searching','downloading')),
		       COUNT(*) FILTER (WHERE status = 'failed'),
		       COUNT(*) FILTER (WHERE status = 'staged')
		FROM wanted_items`).Scan(&active, &failed, &staged)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("CountWantedHealth: %w", err)
	}
	return active, failed, staged, nil
}

func (r *pgWantedRepo) ListActivePeersByStatuses(ctx context.Context, statuses []string) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	var rows *sql.Rows
	var err error
	if len(statuses) > 0 {
		rows, err = r.db.QueryContext(ctx, `SELECT DISTINCT slskd_username FROM wanted_items WHERE COALESCE(slskd_username, '') <> '' AND status = ANY($1)`, pq.Array(statuses))
	} else {
		rows, err = r.db.QueryContext(ctx, `SELECT DISTINCT slskd_username FROM wanted_items WHERE COALESCE(slskd_username, '') <> '' AND status IN ('pending', 'searching', 'downloading', 'staged')`)
	}
	if err != nil {
		return nil, fmt.Errorf("ListActivePeersByStatuses: %w", err)
	}
	defer rows.Close()
	var peers []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil && p != "" {
			peers = append(peers, p)
		}
	}
	if err := rows.Err(); err != nil {
		return peers, fmt.Errorf("ListActivePeersByStatuses: %w", err)
	}
	return peers, nil
}

func (r *pgWantedRepo) ListImportLists(ctx context.Context, enabledOnly bool) ([]ImportListRow, error) {
	if r.db == nil {
		return nil, nil
	}
	query := `
		SELECT id, name, kind, source, enabled,
		       COALESCE(to_char(last_synced_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'), ''),
		       COALESCE(last_error, '')
		FROM import_lists`
	if enabledOnly {
		query += ` WHERE enabled = TRUE`
	}
	query += ` ORDER BY id ASC`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("ListImportLists: %w", err)
	}
	defer rows.Close()
	var out []ImportListRow
	for rows.Next() {
		var l ImportListRow
		if err := rows.Scan(&l.ID, &l.Name, &l.Kind, &l.Source, &l.Enabled, &l.LastSyncedAt, &l.LastError); err != nil {
			return nil, fmt.Errorf("scan wanted item: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListImportLists: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) CreateImportList(ctx context.Context, name, kind, source string) (int64, error) {
	if r.db == nil {
		return 0, sql.ErrConnDone
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO import_lists (name, kind, source)
		VALUES ($1, $2, $3)
		RETURNING id`, strings.TrimSpace(name), strings.TrimSpace(kind), strings.TrimSpace(source)).Scan(&id)
	if err != nil {
		return id, fmt.Errorf("CreateImportList: %w", err)
	}
	return id, nil
}

func (r *pgWantedRepo) ToggleImportList(ctx context.Context, id int64, enabled bool) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE import_lists SET enabled = $2, updated_at = NOW() WHERE id = $1`, id, enabled)
	if err != nil {
		return fmt.Errorf("ToggleImportList: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) DeleteImportList(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM import_lists WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("DeleteImportList: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) UpdateImportListSync(ctx context.Context, id int64, lastErr string, synced bool) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	if synced {
		_, err := r.db.ExecContext(ctx, `
			UPDATE import_lists SET last_synced_at = NOW(), last_error = NULLIF($2, ''), updated_at = NOW()
			WHERE id = $1`, id, lastErr)
		if err != nil {
			return fmt.Errorf("UpdateImportListSync: %w", err)
		}
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE import_lists SET last_error = $2, updated_at = NOW()
		WHERE id = $1`, id, lastErr)
	if err != nil {
		return fmt.Errorf("UpdateImportListSync: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) ReconcileWantedWithLibrary(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items w
		SET status = 'imported', updated_at = NOW(), last_error = NULL
		WHERE w.status IN ('pending', 'searching', 'downloading', 'staged', 'failed')
		  AND (
			(w.kind = 'release' AND w.release_mbid IS NOT NULL AND EXISTS (
				SELECT 1 FROM library_tracks lt WHERE lt.release_mbid = w.release_mbid
			))
			OR (w.kind = 'release_group' AND w.release_mbid IS NOT NULL AND (
				EXISTS (SELECT 1 FROM library_track_meta m WHERE m.release_group_mbid = w.release_mbid::text)
				OR EXISTS (
					SELECT 1 FROM releases r
					JOIN library_tracks lt ON lt.release_mbid = r.mbid
					WHERE r.release_group_mbid = w.release_mbid
				)
			))
			OR (w.kind = 'recording' AND w.recording_mbid IS NOT NULL AND EXISTS (
				SELECT 1 FROM library_tracks lt WHERE lt.recording_mbid = w.recording_mbid
			))
			OR (w.kind = 'recording' AND w.recording_mbid IS NULL AND w.artist_name <> '' AND w.title <> '' AND EXISTS (
				SELECT 1 FROM library_tracks lt
				WHERE LOWER(lt.artist_credit) = LOWER(w.artist_name)
				  AND LOWER(lt.track_title) = LOWER(w.title)
			))
		  )`)
	if err != nil {
		return 0, fmt.Errorf("ReconcileWantedWithLibrary: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) ReconcileStaleActiveWanted(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	var total int64
	resFail, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items w
		SET status = 'failed',
		    last_error = COALESCE(NULLIF(w.last_error, ''), 'acquisition job failed'),
		    updated_at = NOW()
		WHERE w.status IN ('searching', 'downloading')
		  AND w.updated_at < NOW() - INTERVAL '2 minutes'
		  AND NOT EXISTS (
			SELECT 1 FROM jobs j
			WHERE j.status IN ('pending', 'running')
			  AND j.payload ? 'wanted_id'
			  AND (j.payload->>'wanted_id') ~ '^[0-9]+$'
			  AND (j.payload->>'wanted_id')::bigint = w.id
		  )
		  AND EXISTS (
			SELECT 1 FROM jobs j
			WHERE j.status = 'failed'
			  AND j.payload ? 'wanted_id'
			  AND (j.payload->>'wanted_id') ~ '^[0-9]+$'
			  AND (j.payload->>'wanted_id')::bigint = w.id
		  )`)
	if err != nil {
		return 0, fmt.Errorf("ReconcileStaleActiveWanted(failed): %w", err)
	}
	if n, err := resFail.RowsAffected(); err == nil {
		total += n
	}

	resPending, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items w
		SET status = 'pending', updated_at = NOW()
		WHERE w.status IN ('searching', 'downloading')
		  AND w.updated_at < NOW() - INTERVAL '2 minutes'
		  AND NOT EXISTS (
			SELECT 1 FROM jobs j
			WHERE j.status IN ('pending', 'running')
			  AND j.payload ? 'wanted_id'
			  AND (j.payload->>'wanted_id') ~ '^[0-9]+$'
			  AND (j.payload->>'wanted_id')::bigint = w.id
		  )`)
	if err != nil {
		return total, fmt.Errorf("ReconcileStaleActiveWanted: %w", err)
	}
	if n, err := resPending.RowsAffected(); err == nil {
		total += n
	}
	return total, nil
}

func (r *pgWantedRepo) PruneCompletedHistory(ctx context.Context, maxAge time.Duration, keepMin int) (int64, error) {
	if r.db == nil || maxAge <= 0 {
		return 0, nil
	}
	if keepMin < 0 {
		keepMin = 0
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	prunable := pq.Array(domain.WantedStatusStrings(domain.WantedPrunableStatuses))
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM wanted_items
		WHERE status = ANY($1)
		  AND updated_at < $2
		  AND id NOT IN (SELECT id FROM wanted_items ORDER BY updated_at DESC LIMIT $3)`,
		prunable, cutoff, keepMin)
	if err != nil {
		return 0, fmt.Errorf("PruneCompletedHistory: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) RecordSlskdTransferHistory(ctx context.Context, row SlskdTransferHistoryRow) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO slskd_transfer_history (
			wanted_id, username, remote_filename, transfer_id, status, reason,
			source_path, final_path, actual_duration_ms, cleaned_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		row.WantedID,
		strings.TrimSpace(row.Username),
		strings.TrimSpace(row.RemoteFilename),
		strings.TrimSpace(row.TransferID),
		strings.TrimSpace(row.Status),
		strings.TrimSpace(row.Reason),
		strings.TrimSpace(row.SourcePath),
		strings.TrimSpace(row.FinalPath),
		row.ActualDurationMS,
		row.CleanedAt,
	)
	if err != nil {
		return fmt.Errorf("RecordSlskdTransferHistory: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) MarkSlskdTransferCleaned(ctx context.Context, transferID string, cleanedAt time.Time) error {
	if r.db == nil || strings.TrimSpace(transferID) == "" {
		return nil
	}
	if cleanedAt.IsZero() {
		cleanedAt = time.Now().UTC()
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE slskd_transfer_history
		SET cleaned_at = $2
		WHERE transfer_id = $1 AND cleaned_at IS NULL`,
		strings.TrimSpace(transferID), cleanedAt.UTC())
	if err != nil {
		return fmt.Errorf("MarkSlskdTransferCleaned: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) ListSlskdTransferHistory(ctx context.Context, wantedID int64, limit int) ([]SlskdTransferHistoryRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, wanted_id, username, remote_filename, transfer_id, status, reason,
		       source_path, final_path, actual_duration_ms, created_at, cleaned_at
		FROM slskd_transfer_history
		WHERE ($1 = 0 OR wanted_id = $1)
		ORDER BY created_at DESC, id DESC
		LIMIT $2`, wantedID, limit)
	if err != nil {
		return nil, fmt.Errorf("ListSlskdTransferHistory: %w", err)
	}
	defer rows.Close()
	var out []SlskdTransferHistoryRow
	for rows.Next() {
		var item SlskdTransferHistoryRow
		var cleaned sql.NullTime
		if err := rows.Scan(
			&item.ID, &item.WantedID, &item.Username, &item.RemoteFilename, &item.TransferID,
			&item.Status, &item.Reason, &item.SourcePath, &item.FinalPath, &item.ActualDurationMS,
			&item.CreatedAt, &cleaned,
		); err != nil {
			return out, fmt.Errorf("ListSlskdTransferHistory scan: %w", err)
		}
		if cleaned.Valid {
			t := cleaned.Time
			item.CleanedAt = &t
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListSlskdTransferHistory rows: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) ListPrunableAutoWanted(ctx context.Context) ([]WantedPruneRow, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT w.id, w.kind, COALESCE(w.release_mbid::text, ''),
		       COALESCE(w.release_group_mbid::text, rel.release_group_mbid::text, ''),
		       w.artist_name, w.title, COALESCE(w.requested_by, '')
		FROM wanted_items w
		LEFT JOIN releases rel ON rel.mbid = w.release_mbid
		WHERE w.status IN ('pending', 'searching')
		  AND w.kind IN ('release', 'release_group')
		  AND COALESCE(w.requested_by, '') IN ('', 'artist_monitor', 'bulk_missing')
		ORDER BY w.id ASC`)
	if err != nil {
		return nil, fmt.Errorf("ListPrunableAutoWanted: %w", err)
	}
	defer rows.Close()
	return scanWantedPruneRows(rows)
}

func scanWantedPruneRows(rows *sql.Rows) ([]WantedPruneRow, error) {
	var out []WantedPruneRow
	for rows.Next() {
		var row WantedPruneRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.ReleaseMBID, &row.ReleaseGroupMBID, &row.ArtistName, &row.Title, &row.RequestedBy); err != nil {
			return out, fmt.Errorf("ListPrunableAutoWanted scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListPrunableAutoWanted rows: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) CancelWantedWithReason(ctx context.Context, id int64, reason string) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'canceled', last_error = NULLIF($2, ''), updated_at = NOW()
		WHERE id = $1 AND status IN ('pending', 'searching')`, id, reason); err != nil {
		return fmt.Errorf("CancelWantedWithReason wanted: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'failed', last_error = NULLIF($2, ''), updated_at = NOW()
		WHERE status = 'pending'
		  AND payload ? 'wanted_id'
		  AND (payload->>'wanted_id')::bigint = $1`, id, reason); err != nil {
		return fmt.Errorf("CancelWantedWithReason jobs: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) CancelWantedBatch(ctx context.Context, ids []int64, reason string) error {
	if r.db == nil || len(ids) == 0 {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'canceled', last_error = NULLIF($2, ''), updated_at = NOW()
		WHERE id = ANY($1) AND status IN ('pending', 'searching')`, pq.Array(ids), reason); err != nil {
		return fmt.Errorf("CancelWantedBatch wanted: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'failed', last_error = NULLIF($2, ''), updated_at = NOW()
		WHERE status = 'pending'
		  AND payload ? 'wanted_id'
		  AND (payload->>'wanted_id')::bigint = ANY($1)`, pq.Array(ids), reason); err != nil {
		return fmt.Errorf("CancelWantedBatch jobs: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) DeleteWantedBatch(ctx context.Context, ids []int64) error {
	if r.db == nil || len(ids) == 0 {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM jobs
		WHERE status = 'pending'
		  AND payload ? 'wanted_id'
		  AND (payload->>'wanted_id') ~ '^[0-9]+$'
		  AND (payload->>'wanted_id')::bigint = ANY($1)`, pq.Array(ids)); err != nil {
		return fmt.Errorf("DeleteWantedBatch jobs: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM wanted_items
		WHERE id = ANY($1) AND status IN ('pending', 'searching')`, pq.Array(ids)); err != nil {
		return fmt.Errorf("DeleteWantedBatch wanted: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) DeletePrunedHistory(ctx context.Context) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM wanted_items
		WHERE status = 'canceled' AND COALESCE(last_error, '') LIKE 'pruned:%'`)
	if err != nil {
		return 0, fmt.Errorf("DeletePrunedHistory: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) PruneOldSlskdTransferHistory(ctx context.Context, maxAge time.Duration) (int64, error) {
	if r.db == nil || maxAge <= 0 {
		return 0, nil
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	res, err := r.db.ExecContext(ctx, `DELETE FROM slskd_transfer_history WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("PruneOldSlskdTransferHistory: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) PruneExpiredMetadataRefreshLeases(ctx context.Context, now time.Time) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM metadata_refresh_leases WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("PruneExpiredMetadataRefreshLeases: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
