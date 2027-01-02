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

// BlacklistRetryResult holds the wanted item metadata returned when blacklisting a peer and retrying.
type BlacklistRetryResult struct {
	Kind             string
	ReleaseMBID      string
	ReleaseGroupMBID string
	RecordingMBID    string
	Artist           string
	Title            string
}

// YtdlpResetResult holds the recording metadata returned when resetting a wanted item for yt-dlp.
type YtdlpResetResult struct {
	RecordingMBID string
	Artist        string
	Title         string
}

// WantedRow represents a row in wanted_items.
type WantedRow struct {
	ID               int64
	Kind             string
	ReleaseMBID      string
	ReleaseGroupMBID string
	RecordingMBID    string
	ArtistName       string
	Title            string
	Status           string
	SlskdSearchID    string
	SlskdUsername    string
	StagedPath       string
	FailedPeers      []string
	LastError        string
	RequestedBy      string
	CreatedAt        time.Time
	UpdatedAt        time.Time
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
	ListAllWanted(ctx context.Context) ([]WantedRow, error)
	ListWantedByReleaseMBIDs(ctx context.Context, mbids []string) ([]WantedRow, error)
	ListDistinctActiveWantedReleaseMBIDs(ctx context.Context) ([]string, error)
	ListWantedReleaseGroupStatuses(ctx context.Context) (map[string]string, error)
	GetWanted(ctx context.Context, id int64) (WantedRow, bool, error)
	HasActiveWantedForRelease(ctx context.Context, releaseMBID string) (bool, error)
	HasActiveWantedForRecording(ctx context.Context, recordingMBID, artist, title string) (bool, error)
	HasImportedWanted(ctx context.Context, mbid string) (bool, error)
	InsertWanted(ctx context.Context, item WantedInsert) (int64, error)
	UpdateWantedStatus(ctx context.Context, id int64, status domain.WantedStatus, lastErr string) error
	UpdateWantedSearch(ctx context.Context, id int64, searchID, username string) error
	UpdateWantedStaged(ctx context.Context, id int64, stagedPath string) error
	AppendWantedFailedPeer(ctx context.Context, id int64, peer string) error
	DeleteWanted(ctx context.Context, id int64) error
	ClearWantedByStatuses(ctx context.Context, statuses []string) (int64, error)
	DeleteInvalidFailedWanted(ctx context.Context) (int64, error)
	CountActiveWanted(ctx context.Context) (int, error)
	CountWantedActivity(ctx context.Context, filter string) (queueCount, historyCount int, err error)
	ListWantedActivity(ctx context.Context, history bool, filter string, limit int) ([]WantedRow, error)
	CountStagedWanted(ctx context.Context) (int, error)
	CountWantedFailed(ctx context.Context) (int, error)
	CountWantedHealth(ctx context.Context) (active, failed, staged int, err error)
	ListActiveOrFailedWanted(ctx context.Context, limit int) ([]WantedRow, error)
	ListActivePeersByStatuses(ctx context.Context, statuses []string) ([]string, error)
	FindActiveWantedForRelease(ctx context.Context, mbid, artistName, title string) (int64, bool, error)
	FindActiveWantedForRecording(ctx context.Context, mbid string) (int64, bool, error)
	OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) (string, string, error)
	BlacklistPeerAndRetry(ctx context.Context, wantedID int64) (BlacklistRetryResult, error)
	ResetRecordingForYtdlp(ctx context.Context, wantedID int64) (YtdlpResetResult, error)
	ListWantedWithSearchIDs(ctx context.Context, statuses []string) ([]WantedRow, error)
	ListPrunableAutoWanted(ctx context.Context) ([]WantedPruneRow, error)
	CancelWantedWithReason(ctx context.Context, id int64, reason string) error
	CancelWantedBatch(ctx context.Context, ids []int64, reason string) error
	DeleteWantedBatch(ctx context.Context, ids []int64) error
	DeletePrunedHistory(ctx context.Context) (int64, error)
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
	RecordRejectedSource(ctx context.Context, sourceKey, kind, reason string, until time.Time, explicit bool) error
	PruneExpiredRejectedSources(ctx context.Context, now time.Time) (int64, error)
	ClearAutoRejectedSources(ctx context.Context) error
	RecordPeerSuccess(ctx context.Context, username string) error
	RecordPeerFailureStep(ctx context.Context, username string, quarantined bool, lastErr string) (cooldownStep int, err error)
	SetPeerCooldown(ctx context.Context, username string, until time.Time) error
	PruneExpiredPeerCooldowns(ctx context.Context, now time.Time) (int64, error)
	PruneOldSlskdTransferHistory(ctx context.Context, maxAge time.Duration) (int64, error)
	PruneExpiredMetadataRefreshLeases(ctx context.Context, now time.Time) (int64, error)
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

type pgWantedRepo struct{ db dbConn }

const wantedSelectCols = `
	id, kind, COALESCE(release_mbid::text, ''), COALESCE(release_group_mbid::text, ''), COALESCE(recording_mbid::text, ''),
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
	return r.queryWanted(ctx, "ListWanted", `WHERE ($1 = '' OR status = $1) ORDER BY id DESC`, sf)
}

func (r *pgWantedRepo) ListAllWanted(ctx context.Context) ([]WantedRow, error) {
	return r.queryWanted(ctx, "ListAllWanted", `ORDER BY id DESC`)
}

func (r *pgWantedRepo) ListActiveOrFailedWanted(ctx context.Context, limit int) ([]WantedRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	statuses := append(domain.WantedStatusStrings(domain.WantedActiveStatuses), string(domain.WantedStatusFailed))
	return r.queryWanted(ctx, "ListActiveOrFailedWanted", `WHERE status = ANY($1) ORDER BY updated_at DESC, id DESC LIMIT $2`, pq.Array(statuses), limit)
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
		SELECT DISTINCT ON (rg_id) rg_id, status
		FROM (
			SELECT COALESCE(NULLIF(w.release_group_mbid::text, ''), r.release_group_mbid::text, '') AS rg_id,
			       w.status, w.updated_at, w.id
			FROM wanted_items w
			LEFT JOIN releases r ON r.mbid = w.release_mbid
			WHERE w.kind IN ('release', 'release_group')
			  AND w.status IN ('pending', 'searching', 'downloading', 'staged', 'imported', 'failed')
		) sub
		WHERE rg_id <> ''
		ORDER BY rg_id, updated_at DESC, id DESC`)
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
		&w.ID, &w.Kind, &w.ReleaseMBID, &w.ReleaseGroupMBID, &w.RecordingMBID,
		&w.ArtistName, &w.Title, &w.Status, &w.SlskdSearchID, &w.SlskdUsername,
		&w.StagedPath, pq.Array(&w.FailedPeers), &w.LastError,
		&w.RequestedBy, &w.CreatedAt, &w.UpdatedAt,
	); err != nil {
		return WantedRow{}, fmt.Errorf("scan wanted item: %w", err)
	}
	w.ReleaseMBID = domain.NormalizeMBID(w.ReleaseMBID)
	w.ReleaseGroupMBID = domain.NormalizeMBID(w.ReleaseGroupMBID)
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
		status = string(domain.WantedStatusPending)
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

func (r *pgWantedRepo) ListWantedWithSearchIDs(ctx context.Context, statuses []string) ([]WantedRow, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	return r.queryWanted(ctx, "ListWantedWithSearchIDs", `WHERE status = ANY($1) AND COALESCE(slskd_search_id, '') <> ''`, pq.Array(statuses))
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
