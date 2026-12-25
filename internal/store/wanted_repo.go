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

// WantedRow represents a row in wanted_items.
type WantedRow struct {
	ID            int64
	Kind          string
	ReleaseMBID   string
	RecordingMBID string
	ArtistName    string
	Title         string
	Status        string
	SlskdSearchID string
	SlskdUsername string
	StagedPath    string
	FailedPeers   []string
	LastError     string
	RequestedBy   string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// WantedInsert describes a new wanted_items row to insert.
type WantedInsert struct {
	Kind             string
	ReleaseMBID      string
	ReleaseGroupMBID string
	RecordingMBID    string
	ArtistName       string
	Title            string
	Status           string
	RequestedBy      string
}

// PeerRepRow represents a row in slskd_peer_reputation.
type PeerRepRow struct {
	Username        string
	SuccessCount    int
	FailureCount    int
	QuarantineCount int
	LastError       string
	CooldownUntil   *time.Time
	UpdatedAt       time.Time
}

// ImportListRow represents a row in import_lists.
type ImportListRow struct {
	ID           int64
	Name         string
	Kind         string
	Source       string
	Enabled      bool
	LastSyncedAt string
	LastError    string
}

// SlskdTransferHistoryRow represents a persisted slskd transfer attempt record.
type SlskdTransferHistoryRow struct {
	ID               int64
	WantedID         int64
	Username         string
	RemoteFilename   string
	TransferID       string
	Status           string
	Reason           string
	SourcePath       string
	FinalPath        string
	ActualDurationMS int
	CreatedAt        time.Time
	CleanedAt        *time.Time
}

// WantedPruneRow represents a pending/searching auto-queued wanted item eligible for rule pruning.
type WantedPruneRow struct {
	ID               int64
	Kind             string
	ReleaseMBID      string
	ReleaseGroupMBID string
	ArtistName       string
	Title            string
	RequestedBy      string
}

// WantedRepo encapsulates wanted_items, rejected_sources, slskd_peer_reputation, and import_lists SQL.
type WantedRepo interface {
	ListWanted(ctx context.Context, statusFilter string) ([]WantedRow, error)
	ListWantedByReleaseMBIDs(ctx context.Context, mbids []string) ([]WantedRow, error)
	ListDistinctActiveWantedReleaseMBIDs(ctx context.Context) ([]string, error)
	ListWantedReleaseGroupStatuses(ctx context.Context) (map[string]string, error)
	GetWanted(ctx context.Context, id int64) (WantedRow, bool, error)
	HasActiveWantedForRelease(ctx context.Context, releaseMBID string) (bool, error)
	HasActiveWantedForRecording(ctx context.Context, recordingMBID, artist, title string) (bool, error)
	HasImportedWanted(ctx context.Context, mbid string) (bool, error)
	InsertWanted(ctx context.Context, item WantedInsert) (int64, error)
	UpdateWantedStatus(ctx context.Context, id int64, status, lastErr string) error
	UpdateWantedSearch(ctx context.Context, id int64, searchID, username string) error
	UpdateWantedStaged(ctx context.Context, id int64, stagedPath string) error
	AppendWantedFailedPeer(ctx context.Context, id int64, peer string) error
	DeleteWanted(ctx context.Context, id int64) error
	ClearWantedByStatuses(ctx context.Context, statuses []string) (int64, error)
	CountActiveWanted(ctx context.Context) (int, error)
	CountWantedActivity(ctx context.Context, filter string) (queueCount, historyCount int, err error)
	CountStagedWanted(ctx context.Context) (int, error)
	CountWantedFailed(ctx context.Context) (int, error)
	CountWantedHealth(ctx context.Context) (active, failed, staged int, err error)
	ListActiveOrFailedWanted(ctx context.Context, limit int) ([]WantedRow, error)
	ListActivePeersByStatuses(ctx context.Context, statuses []string) ([]string, error)
	FindActiveWantedForRelease(ctx context.Context, mbid, artistName, title string) (int64, bool, error)
	FindActiveWantedForRecording(ctx context.Context, mbid string) (int64, bool, error)
	OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) (string, string, error)
	BlacklistPeerAndRetry(ctx context.Context, wantedID int64) (string, string, string, string, string, error)
	ResetRecordingForYtdlp(ctx context.Context, wantedID int64) (string, string, string, error)
	ListWantedWithSearchIDs(ctx context.Context, statuses []string) ([]WantedRow, error)
	ListPrunableAutoWanted(ctx context.Context) ([]WantedPruneRow, error)
	CancelWantedWithReason(ctx context.Context, id int64, reason string) error
	ResetWantedFailedToPending(ctx context.Context, id int64) error
	HasNonFailedWantedForRecording(ctx context.Context, recMBID, artist, title string) (bool, error)
	HasAnyWantedForRecording(ctx context.Context, recMBID, artist, title string) (bool, error)
	UpdateWantedReleaseMBID(ctx context.Context, id int64, releaseMBID string) error
	ReconcileWantedWithLibrary(ctx context.Context) (int64, error)
	ReconcileStaleActiveWanted(ctx context.Context) (int64, error)
	ScheduleWantedRetry(ctx context.Context, id int64, lastErr string, nextRetry time.Time, maxRetries int) error
	ListWantedFailedPeers(ctx context.Context, wantedID int64) ([]string, error)
	ListActiveStagedPaths(ctx context.Context) ([]string, error)

	IsSourceRejected(ctx context.Context, sourceKey string, now time.Time) (bool, error)
	RecordRejectedSource(ctx context.Context, sourceKey, kind, reason string, until time.Time) error
	PruneExpiredRejectedSources(ctx context.Context, now time.Time) (int64, error)
	RecordPeerSuccess(ctx context.Context, username string) error
	RecordPeerFailure(ctx context.Context, username string, quarantined bool, lastErr string) (failureCount, quarantineCount int, err error)
	RecordPeerFailureStep(ctx context.Context, username string, quarantined bool, lastErr string) (cooldownStep int, err error)
	SetPeerCooldown(ctx context.Context, username string, until time.Time) error
	PruneExpiredPeerCooldowns(ctx context.Context, now time.Time) (int64, error)
	ListCooldownPeers(ctx context.Context) ([]string, error)
	ListPeerReputations(ctx context.Context, limit int) ([]PeerRepRow, error)

	ListImportLists(ctx context.Context, enabledOnly bool) ([]ImportListRow, error)
	CreateImportList(ctx context.Context, name, kind, source string) (int64, error)
	ToggleImportList(ctx context.Context, id int64, enabled bool) error

	RecordSlskdTransferHistory(ctx context.Context, row SlskdTransferHistoryRow) error
	MarkSlskdTransferCleaned(ctx context.Context, transferID string, cleanedAt time.Time) error
	ListSlskdTransferHistory(ctx context.Context, wantedID int64, limit int) ([]SlskdTransferHistoryRow, error)
	DeleteImportList(ctx context.Context, id int64) error
	UpdateImportListSync(ctx context.Context, id int64, lastErr string, synced bool) error
	PruneCompletedHistory(ctx context.Context, maxAge time.Duration, keepMin int) (int64, error)
}

type pgWantedRepo struct{ db *sql.DB }

const wantedSelectCols = `
	id, kind, COALESCE(release_mbid::text, ''), COALESCE(recording_mbid::text, ''),
	artist_name, title, status, COALESCE(slskd_search_id, ''), COALESCE(slskd_username, ''),
	COALESCE(staged_path, ''), COALESCE(failed_peers, '{}'), COALESCE(last_error, ''),
	COALESCE(requested_by, ''), created_at, updated_at`

func (r *pgWantedRepo) queryWanted(ctx context.Context, op, tail string, args ...any) ([]WantedRow, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+wantedSelectCols+` FROM wanted_items `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close()
	return scanWantedRows(rows)
}

func (r *pgWantedRepo) ListWanted(ctx context.Context, statusFilter string) ([]WantedRow, error) {
	sf := strings.TrimSpace(statusFilter)
	return r.queryWanted(ctx, "ListWanted", `WHERE ($1 = '' OR status = $1) ORDER BY id DESC LIMIT 200`, sf)
}

func (r *pgWantedRepo) ListActiveOrFailedWanted(ctx context.Context, limit int) ([]WantedRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	return r.queryWanted(ctx, "ListActiveOrFailedWanted", `WHERE status IN ('pending','queued','searching','downloading','failed','error') ORDER BY updated_at DESC, id DESC LIMIT $1`, limit)
}

func (r *pgWantedRepo) ListWantedByReleaseMBIDs(ctx context.Context, mbids []string) ([]WantedRow, error) {
	if len(mbids) == 0 {
		return nil, nil
	}
	clean := normalizeValidMBIDs(mbids)
	if len(clean) == 0 {
		return nil, nil
	}
	return r.queryWanted(ctx, "ListWantedByReleaseMBIDs", `WHERE release_mbid = ANY($1::uuid[])`, pq.Array(clean))
}

func (r *pgWantedRepo) ListDistinctActiveWantedReleaseMBIDs(ctx context.Context) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT release_mbid::text FROM wanted_items WHERE release_mbid IS NOT NULL AND status <> 'failed'`)
	if err != nil {
		return nil, fmt.Errorf("ListDistinctActiveWantedReleaseMBIDs: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var rm string
		if rows.Scan(&rm) == nil && rm != "" {
			out = append(out, domain.NormalizeMBID(rm))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate wanted items: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) ListWantedReleaseGroupStatuses(ctx context.Context) (map[string]string, error) {
	out := make(map[string]string)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(w.release_group_mbid::text, ''), r.release_group_mbid::text, ''), w.status
		FROM wanted_items w
		LEFT JOIN releases r ON r.mbid = w.release_mbid
		WHERE w.kind IN ('release', 'release_group')`)
	if err != nil {
		return out, fmt.Errorf("ListWantedReleaseGroupStatuses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rgID, st string
		if rows.Scan(&rgID, &st) == nil && rgID != "" {
			out[rgID] = st
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate wanted items: %w", err)
	}
	return out, nil
}

func scanOneWanted(s rowScanner) (WantedRow, error) {
	var w WantedRow
	if err := s.Scan(
		&w.ID, &w.Kind, &w.ReleaseMBID, &w.RecordingMBID,
		&w.ArtistName, &w.Title, &w.Status, &w.SlskdSearchID, &w.SlskdUsername,
		&w.StagedPath, pq.Array(&w.FailedPeers), &w.LastError,
		&w.RequestedBy, &w.CreatedAt, &w.UpdatedAt,
	); err != nil {
		return WantedRow{}, fmt.Errorf("scan wanted item: %w", err)
	}
	w.ReleaseMBID = domain.NormalizeMBID(w.ReleaseMBID)
	w.RecordingMBID = domain.NormalizeMBID(w.RecordingMBID)
	return w, nil
}

func scanWantedRows(rows *sql.Rows) ([]WantedRow, error) {
	var out []WantedRow
	for rows.Next() {
		w, err := scanOneWanted(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("scanWantedRows: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) GetWanted(ctx context.Context, id int64) (WantedRow, bool, error) {
	if r.db == nil {
		return WantedRow{}, false, nil
	}
	w, err := scanOneWanted(r.db.QueryRowContext(ctx, `SELECT `+wantedSelectCols+` FROM wanted_items WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return WantedRow{}, false, nil
	}
	if err != nil {
		return WantedRow{}, false, fmt.Errorf("GetWanted: %w", err)
	}
	return w, true, nil
}

func (r *pgWantedRepo) HasActiveWantedForRelease(ctx context.Context, releaseMBID string) (bool, error) {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return false, nil
	}
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM wanted_items
			WHERE release_mbid = $1::uuid AND status IN ('pending', 'searching', 'downloading', 'staged', 'imported')
		)`, domain.NormalizeMBID(releaseMBID)).Scan(&exists)
	if err != nil {
		return exists, fmt.Errorf("HasActiveWantedForRelease: %w", err)
	}
	return exists, nil
}

func (r *pgWantedRepo) HasActiveWantedForRecording(ctx context.Context, recordingMBID, artist, title string) (bool, error) {
	if r.db == nil {
		return false, nil
	}
	if domain.IsValidMBID(recordingMBID) {
		var exists bool
		err := r.db.QueryRowContext(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM wanted_items
				WHERE recording_mbid = $1::uuid AND status IN ('pending', 'searching', 'downloading', 'staged', 'imported')
			)`, domain.NormalizeMBID(recordingMBID)).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("HasActiveWantedForRecording: %w", err)
		}
		if exists {
			return true, nil
		}
	}
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM wanted_items
			WHERE kind = 'recording'
			  AND LOWER(artist_name) = LOWER($1) AND LOWER(title) = LOWER($2)
			  AND status IN ('pending', 'searching', 'downloading', 'staged', 'imported')
		)`, strings.TrimSpace(artist), strings.TrimSpace(title)).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("HasActiveWantedForRecording: %w", err)
	}
	return exists, nil
}

func (r *pgWantedRepo) HasImportedWanted(ctx context.Context, mbid string) (bool, error) {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM wanted_items
			WHERE status = 'imported'
			  AND (release_mbid = $1::uuid OR release_group_mbid = $1::uuid OR recording_mbid = $1::uuid)
		)`, norm).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("has imported wanted: %w", err)
	}
	return exists, nil
}

func (r *pgWantedRepo) InsertWanted(ctx context.Context, item WantedInsert) (int64, error) {
	if r.db == nil {
		return 0, sql.ErrConnDone
	}
	status := strings.TrimSpace(item.Status)
	if status == "" {
		status = "pending"
	}
	var relArg, recArg any
	if domain.IsValidMBID(item.ReleaseMBID) {
		relArg = domain.NormalizeMBID(item.ReleaseMBID)
	}
	if domain.IsValidMBID(item.RecordingMBID) {
		recArg = domain.NormalizeMBID(item.RecordingMBID)
	}
	var id int64
	if domain.IsValidMBID(item.ReleaseGroupMBID) {
		err := r.db.QueryRowContext(ctx, `
			INSERT INTO wanted_items (kind, release_mbid, release_group_mbid, recording_mbid, artist_name, title, status, requested_by)
			VALUES ($1, $2::uuid, $3::uuid, $4::uuid, $5, $6, $7, $8)
			RETURNING id`,
			item.Kind, relArg, domain.NormalizeMBID(item.ReleaseGroupMBID), recArg,
			strings.TrimSpace(item.ArtistName), strings.TrimSpace(item.Title), status, strings.TrimSpace(item.RequestedBy)).
			Scan(&id)
		if err != nil {
			return id, fmt.Errorf("InsertWanted: %w", err)
		}
		return id, nil
	}
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO wanted_items (kind, release_mbid, recording_mbid, artist_name, title, status, requested_by)
		VALUES ($1, $2::uuid, $3::uuid, $4, $5, $6, $7)
		RETURNING id`,
		item.Kind, relArg, recArg, strings.TrimSpace(item.ArtistName), strings.TrimSpace(item.Title), status, strings.TrimSpace(item.RequestedBy)).
		Scan(&id)
	if err != nil {
		return id, fmt.Errorf("InsertWanted: %w", err)
	}
	return id, nil
}

func (r *pgWantedRepo) UpdateWantedStatus(ctx context.Context, id int64, status, lastErr string) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = $2, last_error = NULLIF($3, ''), updated_at = NOW()
		WHERE id = $1`, id, status, lastErr)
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
	if r.db == nil || len(statuses) == 0 {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM wanted_items WHERE status = ANY($1)`, pq.Array(statuses))
	if err != nil {
		return 0, fmt.Errorf("ClearWantedByStatuses: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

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
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE status NOT IN ('imported','failed','canceled','rejected')`).Scan(&n)
	if err != nil {
		return n, fmt.Errorf("CountActiveWanted: %w", err)
	}
	return n, nil
}

func (r *pgWantedRepo) CountWantedActivity(ctx context.Context, filter string) (queueCount, historyCount int, err error) {
	if r.db == nil {
		return 0, 0, nil
	}
	fl := strings.ToLower(strings.TrimSpace(filter))
	if fl == "" {
		err = r.db.QueryRowContext(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE status NOT IN ('imported','failed','canceled','rejected')),
				COUNT(*) FILTER (WHERE status IN ('imported','failed','canceled','rejected'))
			FROM wanted_items`).Scan(&queueCount, &historyCount)
	} else {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		pat := "%" + esc.Replace(fl) + "%"
		err = r.db.QueryRowContext(ctx, `
			SELECT
				COUNT(*) FILTER (WHERE status NOT IN ('imported','failed','canceled','rejected')),
				COUNT(*) FILTER (WHERE status IN ('imported','failed','canceled','rejected'))
			FROM wanted_items
			WHERE LOWER(COALESCE(artist_name, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(title, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(last_error, '')) LIKE $1 ESCAPE '\'
			   OR LOWER(COALESCE(status, '')) LIKE $1 ESCAPE '\'`, pat).Scan(&queueCount, &historyCount)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("CountWantedActivity: %w", err)
	}
	return queueCount, historyCount, nil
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

func (r *pgWantedRepo) FindActiveWantedForRelease(ctx context.Context, mbid, artistName, title string) (int64, bool, error) {
	if r.db == nil {
		return 0, false, nil
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		SELECT id FROM wanted_items
		WHERE kind IN ('release', 'release_group')
		  AND ((release_mbid = $1) OR (release_group_mbid = $1) OR (release_mbid IS NULL AND release_group_mbid IS NULL AND artist_name = $2 AND title = $3))
		  AND status IN ('pending', 'searching', 'downloading', 'staged')
		ORDER BY id DESC LIMIT 1`, mbid, artistName, title).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return id, err == nil && id > 0, fmt.Errorf("FindActiveWantedForRelease: %w", err)
	}
	return id, err == nil && id > 0, nil
}

func (r *pgWantedRepo) FindActiveWantedForRecording(ctx context.Context, mbid string) (int64, bool, error) {
	if r.db == nil {
		return 0, false, nil
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		SELECT id FROM wanted_items
		WHERE kind = 'recording' AND recording_mbid = $1
		  AND status IN ('pending', 'searching', 'downloading', 'staged')
		ORDER BY id DESC LIMIT 1`, mbid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return id, err == nil && id > 0, fmt.Errorf("FindActiveWantedForRecording: %w", err)
	}
	return id, err == nil && id > 0, nil
}

func (r *pgWantedRepo) OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) (string, string, error) {
	if r.db == nil {
		return "", "", fmt.Errorf("store is nil")
	}
	var artist, title string
	err := r.db.QueryRowContext(ctx, `
		UPDATE wanted_items
		SET release_mbid = $1, status = 'pending', last_error = NULL, updated_at = NOW()
		WHERE id = $2
		RETURNING artist_name, title`, releaseMBID, wantedID).Scan(&artist, &title)
	if err != nil {
		return artist, title, fmt.Errorf("OverrideReleaseMBID: %w", err)
	}
	return artist, title, nil
}

func (r *pgWantedRepo) BlacklistPeerAndRetry(ctx context.Context, wantedID int64) (string, string, string, string, string, error) {
	if r.db == nil {
		return "", "", "", "", "", fmt.Errorf("store is nil")
	}
	var kind, relMBID, recMBID, artist, title string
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
		RETURNING kind, COALESCE(release_mbid::text, ''), COALESCE(recording_mbid::text, ''), artist_name, title`,
		wantedID,
	).Scan(&kind, &relMBID, &recMBID, &artist, &title)
	if err != nil {
		return kind, relMBID, recMBID, artist, title, fmt.Errorf("BlacklistPeerAndRetry: %w", err)
	}
	return kind, relMBID, recMBID, artist, title, nil
}

func (r *pgWantedRepo) ResetRecordingForYtdlp(ctx context.Context, wantedID int64) (string, string, string, error) {
	if r.db == nil {
		return "", "", "", fmt.Errorf("store is nil")
	}
	var recMBID, artist, title string
	err := r.db.QueryRowContext(ctx, `
		UPDATE wanted_items
		SET status = 'pending', last_error = NULL, updated_at = NOW()
		WHERE id = $1 AND kind = 'recording'
		RETURNING COALESCE(recording_mbid::text, ''), artist_name, title`,
		wantedID,
	).Scan(&recMBID, &artist, &title)
	if err != nil {
		return recMBID, artist, title, fmt.Errorf("ResetRecordingForYtdlp: %w", err)
	}
	return recMBID, artist, title, nil
}

func (r *pgWantedRepo) ListWantedWithSearchIDs(ctx context.Context, statuses []string) ([]WantedRow, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	return r.queryWanted(ctx, "ListWantedWithSearchIDs", `WHERE status = ANY($1) AND COALESCE(slskd_search_id, '') <> ''`, pq.Array(statuses))
}

func (r *pgWantedRepo) ResetWantedFailedToPending(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'pending', last_error = NULL, updated_at = NOW()
		WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("ResetWantedFailedToPending: %w", err)
	}
	return nil
}

func (r *pgWantedRepo) HasAnyWantedForRecording(ctx context.Context, recMBID, artist, title string) (bool, error) {
	return r.hasWantedForRecording(ctx, "HasAnyWantedForRecording", recMBID, artist, title, "")
}

func (r *pgWantedRepo) HasNonFailedWantedForRecording(ctx context.Context, recMBID, artist, title string) (bool, error) {
	return r.hasWantedForRecording(ctx, "HasNonFailedWantedForRecording", recMBID, artist, title, " AND status <> 'failed'")
}

func (r *pgWantedRepo) hasWantedForRecording(ctx context.Context, op, recMBID, artist, title, extraWhere string) (bool, error) {
	if r.db == nil {
		return false, nil
	}
	var exists bool
	if domain.IsValidMBID(recMBID) {
		err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM wanted_items WHERE recording_mbid = $1::uuid`+extraWhere+`)`, domain.NormalizeMBID(recMBID)).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("%s: %w", op, err)
		}
		if exists {
			return true, nil
		}
	}
	if strings.TrimSpace(artist) != "" && strings.TrimSpace(title) != "" {
		err := r.db.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM wanted_items
				WHERE kind = 'recording'
				  AND LOWER(COALESCE(artist_name, '')) = LOWER($1)
				  AND LOWER(COALESCE(title, '')) = LOWER($2)`+extraWhere+`
			)`, strings.TrimSpace(artist), strings.TrimSpace(title)).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("%s: %w", op, err)
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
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

func (r *pgWantedRepo) ListWantedFailedPeers(ctx context.Context, wantedID int64) ([]string, error) {
	if r.db == nil || wantedID <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT UNNEST(failed_peers) FROM wanted_items WHERE id = $1 AND array_length(failed_peers, 1) > 0`, wantedID)
	if err != nil {
		return nil, fmt.Errorf("ListWantedFailedPeers: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil && p != "" {
			out = append(out, p)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListWantedFailedPeers: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) ListActiveStagedPaths(ctx context.Context) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(staged_path, '') FROM wanted_items
		WHERE status IN ('pending', 'searching', 'downloading', 'staged')
		  AND COALESCE(staged_path, '') <> ''`)
	if err != nil {
		return nil, fmt.Errorf("ListActiveStagedPaths: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil && p != "" {
			out = append(out, p)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListActiveStagedPaths: %w", err)
	}
	return out, nil
}

func (r *pgWantedRepo) IsSourceRejected(ctx context.Context, sourceKey string, now time.Time) (bool, error) {
	if r.db == nil || strings.TrimSpace(sourceKey) == "" {
		return false, nil
	}
	var until time.Time
	err := r.db.QueryRowContext(ctx, `SELECT cooldown_until FROM rejected_sources WHERE source_key = $1`, sourceKey).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("IsSourceRejected: %w", err)
	}
	return now.Before(until), nil
}

func (r *pgWantedRepo) RecordRejectedSource(ctx context.Context, sourceKey, kind, reason string, until time.Time) error {
	if r.db == nil || strings.TrimSpace(sourceKey) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO rejected_sources (source_key, kind, reason, cooldown_until, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (source_key) DO UPDATE SET
			kind = EXCLUDED.kind,
			reason = EXCLUDED.reason,
			cooldown_until = EXCLUDED.cooldown_until,
			updated_at = NOW()`,
		sourceKey, kind, reason, until)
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
	res, err := r.db.ExecContext(ctx, `DELETE FROM rejected_sources WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("prune expired rejected_sources: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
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

func (r *pgWantedRepo) RecordPeerFailure(ctx context.Context, username string, quarantined bool, lastErr string) (int, int, error) {
	u := strings.TrimSpace(username)
	if r.db == nil || u == "" {
		return 0, 0, nil
	}
	failInc, quarInc := 1, 0
	if quarantined {
		failInc, quarInc = 0, 1
	}
	var fc, qc int
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO slskd_peer_reputation (username, failure_count, quarantine_count, cooldown_step, last_error, updated_at)
		VALUES ($1, $2, $3, 1, NULLIF($4, ''), NOW())
		ON CONFLICT (username) DO UPDATE SET
			failure_count = slskd_peer_reputation.failure_count + $2,
			quarantine_count = slskd_peer_reputation.quarantine_count + $3,
			cooldown_step = slskd_peer_reputation.cooldown_step + 1,
			last_error = NULLIF($4, ''),
			updated_at = NOW()
		RETURNING failure_count, quarantine_count`,
		u, failInc, quarInc, lastErr).Scan(&fc, &qc)
	if err != nil {
		return fc, qc, fmt.Errorf("RecordPeerFailure: %w", err)
	}
	return fc, qc, nil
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
	return n, nil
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
	res, err := r.db.ExecContext(ctx, `
		UPDATE wanted_items w
		SET status = 'pending', updated_at = NOW()
		WHERE w.status IN ('searching', 'downloading')
		  AND NOT EXISTS (
			SELECT 1 FROM jobs j
			WHERE j.status IN ('pending', 'running')
			  AND (j.payload->>'wanted_id')::bigint = w.id
		  )`)
	if err != nil {
		return 0, fmt.Errorf("ReconcileStaleActiveWanted: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgWantedRepo) PruneCompletedHistory(ctx context.Context, maxAge time.Duration, keepMin int) (int64, error) {
	if r.db == nil || maxAge <= 0 {
		return 0, nil
	}
	if keepMin < 0 {
		keepMin = 0
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM wanted_items
		WHERE status IN ('imported', 'completed', 'cancelled', 'skipped')
		  AND updated_at < $1
		  AND id NOT IN (SELECT id FROM wanted_items ORDER BY updated_at DESC LIMIT $2)`,
		cutoff, keepMin)
	if err != nil {
		return 0, fmt.Errorf("PruneCompletedHistory: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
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
		  AND (payload->>'wanted_id')::bigint = $1`, id, reason); err != nil {
		return fmt.Errorf("CancelWantedWithReason jobs: %w", err)
	}
	return nil
}
