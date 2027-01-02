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

// UploadSessionRow represents a row in upload_sessions.
type UploadSessionRow struct {
	ID                 string
	Status             string
	Phase              string
	Message            string
	LastError          string
	Mode               string
	Source             string
	SourcePath         string
	Actor              string
	TotalBytes         int64
	ReceivedBytes      int64
	Done               int
	Total              int
	ETASec             int
	ImportedCount      int
	TotalTracks        int
	ResultURL          string
	ResultLabel        string
	FilesJSON          json.RawMessage
	CanRetry           bool
	CanImportUnmatched bool
	RetryAt            *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// UploadAlbumGroupRow represents a row in upload_album_groups.
type UploadAlbumGroupRow struct {
	ID                  int64
	SessionID           string
	GroupKey            string
	AlbumTitle          string
	AlbumArtist         string
	Year                int
	Genres              string
	MultiDisc           bool
	ReleaseMBID         string
	ReleaseMBIDExplicit bool
	DuplicateCount      int
	MatchPhase          string
	MatchStepFlags      json.RawMessage
	AcoustIDHitsJSON    json.RawMessage
	LastError           string
	CanRetry            bool
	CanImportUnmatched  bool
	RetryAt             *time.Time
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// UploadSessionTrackRow represents a row in upload_session_tracks.
type UploadSessionTrackRow struct {
	ID                int64
	SessionID         string
	GroupKey          string
	RelPath           string
	SrcPath           string
	DstPath           string
	Title             string
	Artist            string
	Album             string
	AlbumArtist       string
	DiscNumber        int
	TrackNumber       int
	Year              int
	Genres            string
	DurationMS        int
	BitrateKbps       int
	BitDepth          int
	SampleRate        int
	SizeBytes         int64
	MtimeNs           int64
	Quality           string
	ISRC              string
	ReleaseMBID       string
	RecordingMBID     string
	ReleaseGroupMBID  string
	ReleaseTrackMBID  string
	ArtistMBIDs       []string
	AlbumArtistMBIDs  []string
	FPCalcHash        string
	FPCalcDone        bool
	AcoustIDDone      bool
	MatchDone         bool
	AcoustIDScore     float64
	DuplicateExisting bool
	ImportState       string
	LastError         string
	RetryAt           *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// UploadRepo encapsulates durable upload session, album group, and track persistence.
type UploadRepo interface {
	UpsertSession(ctx context.Context, row UploadSessionRow) error
	GetSession(ctx context.Context, id string) (UploadSessionRow, bool, error)
	ListSessionsPage(ctx context.Context, limit, offset int) ([]UploadSessionRow, int, error)
	UpdateSessionProgress(ctx context.Context, id, status, phase, message string, done, total, etaSec int) error
	CountSessionBadgeStates(ctx context.Context) (errCnt, warnCnt, activeCnt int, err error)
	DeleteSession(ctx context.Context, id string) error

	ReplaceAlbumGroups(ctx context.Context, sessionID string, groups []UploadAlbumGroupRow) error
	UpsertAlbumGroup(ctx context.Context, row UploadAlbumGroupRow) error
	ListAlbumGroups(ctx context.Context, sessionID string) ([]UploadAlbumGroupRow, error)
	GetAlbumGroup(ctx context.Context, sessionID, groupKey string) (UploadAlbumGroupRow, bool, error)
	UpdateAlbumGroupMatchState(ctx context.Context, sessionID, groupKey, phase, lastErr string, canRetry, canImportUnmatched bool, retryAt *time.Time, stepFlags, hitsJSON json.RawMessage, releaseMBID string) error

	UpsertSessionTracks(ctx context.Context, sessionID string, tracks []UploadSessionTrackRow) error
	ListSessionTracks(ctx context.Context, sessionID string) ([]UploadSessionTrackRow, error)
	ListSessionTracksByGroup(ctx context.Context, sessionID, groupKey string) ([]UploadSessionTrackRow, error)
	UpdateTrackImportState(ctx context.Context, sessionID, relPath, state, dstPath, lastErr string) error
	UpdateTrackMatchState(ctx context.Context, sessionID, relPath, fpcalcHash string, fpcalcDone, acoustidDone, matchDone bool, score float64, recMBID, relMBID, rgMBID, rtMBID string) error
	ResetFailedTracksForRetry(ctx context.Context, sessionID string) (int64, error)
}

type pgUploadRepo struct {
	db dbConn
}

func jsonOrDefault(raw json.RawMessage, fallback string) string {
	if len(raw) == 0 {
		return fallback
	}
	return string(raw)
}

func (r *pgUploadRepo) UpsertSession(ctx context.Context, row UploadSessionRow) error {
	if r.db == nil || row.ID == "" {
		return nil
	}
	source := row.Source
	if source == "" {
		source = "browser"
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO upload_sessions (
			id, status, phase, message, last_error, mode, source, source_path, actor,
			total_bytes, received_bytes, done, total, eta_sec,
			imported_count, total_tracks, result_url, result_label,
			files_json, can_retry, can_import_unmatched, retry_at, updated_at
		)
		VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9,
			$10, $11, $12, $13, $14,
			$15, $16, $17, $18,
			$19::jsonb, $20, $21, $22, NOW()
		)
		ON CONFLICT (id) DO UPDATE SET
			status = EXCLUDED.status,
			phase = EXCLUDED.phase,
			message = EXCLUDED.message,
			last_error = EXCLUDED.last_error,
			mode = EXCLUDED.mode,
			source = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source ELSE upload_sessions.source END,
			source_path = CASE WHEN EXCLUDED.source_path <> '' THEN EXCLUDED.source_path ELSE upload_sessions.source_path END,
			actor = CASE WHEN EXCLUDED.actor <> '' THEN EXCLUDED.actor ELSE upload_sessions.actor END,
			total_bytes = EXCLUDED.total_bytes,
			received_bytes = EXCLUDED.received_bytes,
			done = EXCLUDED.done,
			total = EXCLUDED.total,
			eta_sec = EXCLUDED.eta_sec,
			imported_count = EXCLUDED.imported_count,
			total_tracks = EXCLUDED.total_tracks,
			result_url = EXCLUDED.result_url,
			result_label = EXCLUDED.result_label,
			files_json = EXCLUDED.files_json,
			can_retry = EXCLUDED.can_retry,
			can_import_unmatched = EXCLUDED.can_import_unmatched,
			retry_at = EXCLUDED.retry_at,
			updated_at = NOW()`,
		row.ID, row.Status, row.Phase, row.Message, row.LastError, row.Mode, source, row.SourcePath, row.Actor,
		row.TotalBytes, row.ReceivedBytes, row.Done, row.Total, row.ETASec,
		row.ImportedCount, row.TotalTracks, row.ResultURL, row.ResultLabel,
		jsonOrDefault(row.FilesJSON, "[]"), row.CanRetry, row.CanImportUnmatched, row.RetryAt,
	)
	if err != nil {
		return fmt.Errorf("upsert upload session %s: %w", row.ID, err)
	}
	return nil
}

func scanUploadSessionRow(sc interface{ Scan(...any) error }) (UploadSessionRow, error) {
	var row UploadSessionRow
	var filesBytes []byte
	var retryAt sql.NullTime
	if err := sc.Scan(
		&row.ID, &row.Status, &row.Phase, &row.Message, &row.LastError, &row.Mode, &row.Source, &row.SourcePath, &row.Actor,
		&row.TotalBytes, &row.ReceivedBytes, &row.Done, &row.Total, &row.ETASec,
		&row.ImportedCount, &row.TotalTracks, &row.ResultURL, &row.ResultLabel,
		&filesBytes, &row.CanRetry, &row.CanImportUnmatched, &retryAt, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		return UploadSessionRow{}, err
	}
	if len(filesBytes) > 0 {
		row.FilesJSON = json.RawMessage(filesBytes)
	}
	if retryAt.Valid {
		t := retryAt.Time
		row.RetryAt = &t
	}
	return row, nil
}

const uploadSessionCols = `
	id, status, phase, message, last_error, mode, source, source_path, actor,
	total_bytes, received_bytes, done, total, eta_sec,
	imported_count, total_tracks, result_url, result_label,
	files_json, can_retry, can_import_unmatched, retry_at, created_at, updated_at`

func (r *pgUploadRepo) GetSession(ctx context.Context, id string) (UploadSessionRow, bool, error) {
	if r.db == nil || id == "" {
		return UploadSessionRow{}, false, nil
	}
	row, err := scanUploadSessionRow(r.db.QueryRowContext(ctx, `SELECT `+uploadSessionCols+` FROM upload_sessions WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSessionRow{}, false, nil
	}
	if err != nil {
		return UploadSessionRow{}, false, fmt.Errorf("get upload session %s: %w", id, err)
	}
	return row, true, nil
}

func (r *pgUploadRepo) ListSessionsPage(ctx context.Context, limit, offset int) ([]UploadSessionRow, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 25
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM upload_sessions`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count upload sessions: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+uploadSessionCols+` FROM upload_sessions ORDER BY updated_at DESC, id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list upload sessions: %w", err)
	}
	defer rows.Close()
	var out []UploadSessionRow
	for rows.Next() {
		row, err := scanUploadSessionRow(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan upload session: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate upload sessions: %w", err)
	}
	return out, total, nil
}

func (r *pgUploadRepo) UpdateSessionProgress(ctx context.Context, id, status, phase, message string, done, total, etaSec int) error {
	if r.db == nil || id == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE upload_sessions
		SET status = CASE WHEN $2 <> '' THEN $2 ELSE status END,
		    phase = CASE WHEN $3 <> '' THEN $3 ELSE phase END,
		    message = CASE WHEN $4 <> '' THEN $4 ELSE message END,
		    done = CASE WHEN $5 >= 0 THEN $5 ELSE done END,
		    total = CASE WHEN $6 > 0 THEN $6 ELSE total END,
		    eta_sec = CASE WHEN $7 >= 0 THEN $7 ELSE eta_sec END,
		    updated_at = NOW()
		WHERE id = $1`, id, status, phase, message, done, total, etaSec)
	if err != nil {
		return fmt.Errorf("update upload session progress %s: %w", id, err)
	}
	return nil
}

func (r *pgUploadRepo) CountSessionBadgeStates(ctx context.Context) (errCnt, warnCnt, activeCnt int, err error) {
	if r.db == nil {
		return 0, 0, 0, nil
	}
	err = r.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN status IN ('error', 'paused') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status IN ('ready', 'partial_failed') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status IN ('uploading', 'extracting', 'importing') THEN 1 ELSE 0 END), 0)
		FROM upload_sessions`).Scan(&errCnt, &warnCnt, &activeCnt)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("count upload session badge states: %w", err)
	}
	return errCnt, warnCnt, activeCnt, nil
}

func (r *pgUploadRepo) DeleteSession(ctx context.Context, id string) error {
	if r.db == nil || id == "" {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete upload session %s: %w", id, err)
	}
	return nil
}

func (r *pgUploadRepo) ReplaceAlbumGroups(ctx context.Context, sessionID string, groups []UploadAlbumGroupRow) error {
	if r.db == nil || sessionID == "" {
		return nil
	}
	return runConnTx(ctx, r.db, "replace upload album groups", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM upload_album_groups WHERE session_id = $1`, sessionID); err != nil {
			return err
		}
		for _, g := range groups {
			g.SessionID = sessionID
			if err := upsertAlbumGroupExec(ctx, tx, g); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *pgUploadRepo) UpsertAlbumGroup(ctx context.Context, row UploadAlbumGroupRow) error {
	if r.db == nil || row.SessionID == "" || row.GroupKey == "" {
		return nil
	}
	return upsertAlbumGroupExec(ctx, r.db, row)
}

func upsertAlbumGroupExec(ctx context.Context, exec sqlExecer, row UploadAlbumGroupRow) error {
	_, err := exec.ExecContext(ctx, `
		INSERT INTO upload_album_groups (
			session_id, group_key, album_title, album_artist, year, genres,
			multi_disc, release_mbid, release_mbid_explicit, duplicate_count,
			match_phase, match_step_flags, acoustid_hits_json,
			last_error, can_retry, can_import_unmatched, retry_at, updated_at
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12::jsonb, $13::jsonb,
			$14, $15, $16, $17, NOW()
		)
		ON CONFLICT (session_id, group_key) DO UPDATE SET
			album_title = EXCLUDED.album_title,
			album_artist = EXCLUDED.album_artist,
			year = EXCLUDED.year,
			genres = EXCLUDED.genres,
			multi_disc = EXCLUDED.multi_disc,
			release_mbid = EXCLUDED.release_mbid,
			release_mbid_explicit = EXCLUDED.release_mbid_explicit,
			duplicate_count = EXCLUDED.duplicate_count,
			match_phase = CASE WHEN EXCLUDED.match_phase <> '' THEN EXCLUDED.match_phase ELSE upload_album_groups.match_phase END,
			match_step_flags = CASE WHEN EXCLUDED.match_step_flags <> '{}'::jsonb THEN EXCLUDED.match_step_flags ELSE upload_album_groups.match_step_flags END,
			acoustid_hits_json = CASE WHEN EXCLUDED.acoustid_hits_json <> '[]'::jsonb THEN EXCLUDED.acoustid_hits_json ELSE upload_album_groups.acoustid_hits_json END,
			last_error = EXCLUDED.last_error,
			can_retry = EXCLUDED.can_retry,
			can_import_unmatched = EXCLUDED.can_import_unmatched,
			retry_at = EXCLUDED.retry_at,
			updated_at = NOW()`,
		row.SessionID, row.GroupKey, row.AlbumTitle, row.AlbumArtist, row.Year, row.Genres,
		row.MultiDisc, row.ReleaseMBID, row.ReleaseMBIDExplicit, row.DuplicateCount,
		row.MatchPhase, jsonOrDefault(row.MatchStepFlags, "{}"), jsonOrDefault(row.AcoustIDHitsJSON, "[]"),
		row.LastError, row.CanRetry, row.CanImportUnmatched, row.RetryAt,
	)
	if err != nil {
		return fmt.Errorf("upsert upload album group %s/%s: %w", row.SessionID, row.GroupKey, err)
	}
	return nil
}

const uploadAlbumGroupCols = `
	id, session_id, group_key, album_title, album_artist, year, genres,
	multi_disc, release_mbid, release_mbid_explicit, duplicate_count,
	match_phase, match_step_flags, acoustid_hits_json,
	last_error, can_retry, can_import_unmatched, retry_at, created_at, updated_at`

func scanUploadAlbumGroupRow(sc interface{ Scan(...any) error }) (UploadAlbumGroupRow, error) {
	var row UploadAlbumGroupRow
	var flagsBytes, hitsBytes []byte
	var retryAt sql.NullTime
	if err := sc.Scan(
		&row.ID, &row.SessionID, &row.GroupKey, &row.AlbumTitle, &row.AlbumArtist, &row.Year, &row.Genres,
		&row.MultiDisc, &row.ReleaseMBID, &row.ReleaseMBIDExplicit, &row.DuplicateCount,
		&row.MatchPhase, &flagsBytes, &hitsBytes,
		&row.LastError, &row.CanRetry, &row.CanImportUnmatched, &retryAt, &row.CreatedAt, &row.UpdatedAt,
	); err != nil {
		return UploadAlbumGroupRow{}, err
	}
	if len(flagsBytes) > 0 {
		row.MatchStepFlags = json.RawMessage(flagsBytes)
	}
	if len(hitsBytes) > 0 {
		row.AcoustIDHitsJSON = json.RawMessage(hitsBytes)
	}
	if retryAt.Valid {
		t := retryAt.Time
		row.RetryAt = &t
	}
	return row, nil
}

func (r *pgUploadRepo) ListAlbumGroups(ctx context.Context, sessionID string) ([]UploadAlbumGroupRow, error) {
	if r.db == nil || sessionID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+uploadAlbumGroupCols+` FROM upload_album_groups WHERE session_id = $1 ORDER BY id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list upload album groups %s: %w", sessionID, err)
	}
	defer rows.Close()
	var out []UploadAlbumGroupRow
	for rows.Next() {
		row, err := scanUploadAlbumGroupRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan upload album group: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate upload album groups %s: %w", sessionID, err)
	}
	return out, nil
}

func (r *pgUploadRepo) GetAlbumGroup(ctx context.Context, sessionID, groupKey string) (UploadAlbumGroupRow, bool, error) {
	if r.db == nil || sessionID == "" || groupKey == "" {
		return UploadAlbumGroupRow{}, false, nil
	}
	row, err := scanUploadAlbumGroupRow(r.db.QueryRowContext(ctx, `SELECT `+uploadAlbumGroupCols+` FROM upload_album_groups WHERE session_id = $1 AND group_key = $2`, sessionID, groupKey))
	if errors.Is(err, sql.ErrNoRows) {
		return UploadAlbumGroupRow{}, false, nil
	}
	if err != nil {
		return UploadAlbumGroupRow{}, false, fmt.Errorf("get upload album group %s/%s: %w", sessionID, groupKey, err)
	}
	return row, true, nil
}

func (r *pgUploadRepo) UpdateAlbumGroupMatchState(ctx context.Context, sessionID, groupKey, phase, lastErr string, canRetry, canImportUnmatched bool, retryAt *time.Time, stepFlags, hitsJSON json.RawMessage, releaseMBID string) error {
	if r.db == nil || sessionID == "" || groupKey == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE upload_album_groups
		SET match_phase = $3,
		    last_error = $4,
		    can_retry = $5,
		    can_import_unmatched = $6,
		    retry_at = $7,
		    match_step_flags = CASE WHEN $8 <> '' THEN $8::jsonb ELSE match_step_flags END,
		    acoustid_hits_json = CASE WHEN $9 <> '' THEN $9::jsonb ELSE acoustid_hits_json END,
		    release_mbid = CASE WHEN $10 <> '' THEN $10 ELSE release_mbid END,
		    updated_at = NOW()
		WHERE session_id = $1 AND group_key = $2`,
		sessionID, groupKey, phase, lastErr, canRetry, canImportUnmatched, retryAt,
		string(stepFlags), string(hitsJSON), releaseMBID,
	)
	if err != nil {
		return fmt.Errorf("update upload album group match state %s/%s: %w", sessionID, groupKey, err)
	}
	return nil
}

func (r *pgUploadRepo) UpsertSessionTracks(ctx context.Context, sessionID string, tracks []UploadSessionTrackRow) error {
	if r.db == nil || sessionID == "" || len(tracks) == 0 {
		return nil
	}
	return runConnTx(ctx, r.db, "upsert upload session tracks", func(tx dbConn) error {
		for _, tr := range tracks {
			state := tr.ImportState
			if state == "" {
				state = "pending"
			}
			artMBIDs := tr.ArtistMBIDs
			if artMBIDs == nil {
				artMBIDs = []string{}
			}
			albArtMBIDs := tr.AlbumArtistMBIDs
			if albArtMBIDs == nil {
				albArtMBIDs = []string{}
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO upload_session_tracks (
					session_id, group_key, relpath, src_path, dst_path,
					title, artist, album, album_artist, disc_number, track_number,
					year, genres, duration_ms, bitrate_kbps, bit_depth, sample_rate,
					size_bytes, mtime_ns, quality, isrc,
					release_mbid, recording_mbid, release_group_mbid, release_track_mbid,
					artist_mbids, album_artist_mbids,
					fpcalc_hash, fpcalc_done, acoustid_done, match_done, acoustid_score,
					duplicate_existing, import_state, last_error, retry_at, updated_at
				)
				VALUES (
					$1, $2, $3, $4, $5,
					$6, $7, $8, $9, $10, $11,
					$12, $13, $14, $15, $16, $17,
					$18, $19, $20, $21,
					$22, $23, $24, $25,
					$26, $27,
					$28, $29, $30, $31, $32,
					$33, $34, $35, $36, NOW()
				)
				ON CONFLICT (session_id, relpath) DO UPDATE SET
					group_key = EXCLUDED.group_key,
					src_path = EXCLUDED.src_path,
					dst_path = CASE WHEN EXCLUDED.dst_path <> '' THEN EXCLUDED.dst_path ELSE upload_session_tracks.dst_path END,
					title = EXCLUDED.title,
					artist = EXCLUDED.artist,
					album = EXCLUDED.album,
					album_artist = EXCLUDED.album_artist,
					disc_number = EXCLUDED.disc_number,
					track_number = EXCLUDED.track_number,
					year = EXCLUDED.year,
					genres = EXCLUDED.genres,
					duration_ms = EXCLUDED.duration_ms,
					bitrate_kbps = EXCLUDED.bitrate_kbps,
					bit_depth = EXCLUDED.bit_depth,
					sample_rate = EXCLUDED.sample_rate,
					size_bytes = EXCLUDED.size_bytes,
					mtime_ns = EXCLUDED.mtime_ns,
					quality = EXCLUDED.quality,
					isrc = EXCLUDED.isrc,
					release_mbid = CASE WHEN EXCLUDED.release_mbid <> '' THEN EXCLUDED.release_mbid ELSE upload_session_tracks.release_mbid END,
					recording_mbid = CASE WHEN EXCLUDED.recording_mbid <> '' THEN EXCLUDED.recording_mbid ELSE upload_session_tracks.recording_mbid END,
					release_group_mbid = CASE WHEN EXCLUDED.release_group_mbid <> '' THEN EXCLUDED.release_group_mbid ELSE upload_session_tracks.release_group_mbid END,
					release_track_mbid = CASE WHEN EXCLUDED.release_track_mbid <> '' THEN EXCLUDED.release_track_mbid ELSE upload_session_tracks.release_track_mbid END,
					artist_mbids = CASE WHEN array_length(EXCLUDED.artist_mbids, 1) > 0 THEN EXCLUDED.artist_mbids ELSE upload_session_tracks.artist_mbids END,
					album_artist_mbids = CASE WHEN array_length(EXCLUDED.album_artist_mbids, 1) > 0 THEN EXCLUDED.album_artist_mbids ELSE upload_session_tracks.album_artist_mbids END,
					duplicate_existing = EXCLUDED.duplicate_existing,
					updated_at = NOW()`,
				sessionID, tr.GroupKey, tr.RelPath, tr.SrcPath, tr.DstPath,
				tr.Title, tr.Artist, tr.Album, tr.AlbumArtist, tr.DiscNumber, tr.TrackNumber,
				tr.Year, tr.Genres, tr.DurationMS, tr.BitrateKbps, tr.BitDepth, tr.SampleRate,
				tr.SizeBytes, tr.MtimeNs, tr.Quality, tr.ISRC,
				tr.ReleaseMBID, tr.RecordingMBID, tr.ReleaseGroupMBID, tr.ReleaseTrackMBID,
				pq.Array(artMBIDs), pq.Array(albArtMBIDs),
				tr.FPCalcHash, tr.FPCalcDone, tr.AcoustIDDone, tr.MatchDone, tr.AcoustIDScore,
				tr.DuplicateExisting, state, tr.LastError, tr.RetryAt,
			); err != nil {
				return fmt.Errorf("upsert upload track %s/%s: %w", sessionID, tr.RelPath, err)
			}
		}
		return nil
	})
}

const uploadSessionTrackCols = `
	id, session_id, group_key, relpath, src_path, dst_path,
	title, artist, album, album_artist, disc_number, track_number,
	year, genres, duration_ms, bitrate_kbps, bit_depth, sample_rate,
	size_bytes, mtime_ns, quality, isrc,
	release_mbid, recording_mbid, release_group_mbid, release_track_mbid,
	artist_mbids, album_artist_mbids,
	fpcalc_hash, fpcalc_done, acoustid_done, match_done, acoustid_score,
	duplicate_existing, import_state, last_error, retry_at, created_at, updated_at`

func scanUploadSessionTracks(rows *sql.Rows) ([]UploadSessionTrackRow, error) {
	var out []UploadSessionTrackRow
	for rows.Next() {
		var tr UploadSessionTrackRow
		var retryAt sql.NullTime
		if err := rows.Scan(
			&tr.ID, &tr.SessionID, &tr.GroupKey, &tr.RelPath, &tr.SrcPath, &tr.DstPath,
			&tr.Title, &tr.Artist, &tr.Album, &tr.AlbumArtist, &tr.DiscNumber, &tr.TrackNumber,
			&tr.Year, &tr.Genres, &tr.DurationMS, &tr.BitrateKbps, &tr.BitDepth, &tr.SampleRate,
			&tr.SizeBytes, &tr.MtimeNs, &tr.Quality, &tr.ISRC,
			&tr.ReleaseMBID, &tr.RecordingMBID, &tr.ReleaseGroupMBID, &tr.ReleaseTrackMBID,
			pq.Array(&tr.ArtistMBIDs), pq.Array(&tr.AlbumArtistMBIDs),
			&tr.FPCalcHash, &tr.FPCalcDone, &tr.AcoustIDDone, &tr.MatchDone, &tr.AcoustIDScore,
			&tr.DuplicateExisting, &tr.ImportState, &tr.LastError, &retryAt, &tr.CreatedAt, &tr.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan upload session track: %w", err)
		}
		if retryAt.Valid {
			t := retryAt.Time
			tr.RetryAt = &t
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate upload session tracks: %w", err)
	}
	return out, nil
}

func (r *pgUploadRepo) ListSessionTracks(ctx context.Context, sessionID string) ([]UploadSessionTrackRow, error) {
	if r.db == nil || sessionID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+uploadSessionTrackCols+`
		FROM upload_session_tracks
		WHERE session_id = $1
		ORDER BY disc_number ASC, track_number ASC, relpath ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list upload session tracks %s: %w", sessionID, err)
	}
	defer rows.Close()
	return scanUploadSessionTracks(rows)
}

func (r *pgUploadRepo) ListSessionTracksByGroup(ctx context.Context, sessionID, groupKey string) ([]UploadSessionTrackRow, error) {
	if r.db == nil || sessionID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+uploadSessionTrackCols+`
		FROM upload_session_tracks
		WHERE session_id = $1 AND group_key = $2
		ORDER BY disc_number ASC, track_number ASC, relpath ASC`, sessionID, groupKey)
	if err != nil {
		return nil, fmt.Errorf("list upload session tracks by group %s/%s: %w", sessionID, groupKey, err)
	}
	defer rows.Close()
	return scanUploadSessionTracks(rows)
}

func (r *pgUploadRepo) UpdateTrackImportState(ctx context.Context, sessionID, relPath, state, dstPath, lastErr string) error {
	if r.db == nil || sessionID == "" || relPath == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE upload_session_tracks
		SET import_state = $3,
		    dst_path = CASE WHEN $4 <> '' THEN $4 ELSE dst_path END,
		    last_error = $5,
		    updated_at = NOW()
		WHERE session_id = $1 AND relpath = $2`,
		sessionID, relPath, state, dstPath, lastErr,
	)
	if err != nil {
		return fmt.Errorf("update upload track import state %s/%s: %w", sessionID, relPath, err)
	}
	return nil
}

func (r *pgUploadRepo) UpdateTrackMatchState(ctx context.Context, sessionID, relPath, fpcalcHash string, fpcalcDone, acoustidDone, matchDone bool, score float64, recMBID, relMBID, rgMBID, rtMBID string) error {
	if r.db == nil || sessionID == "" || relPath == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE upload_session_tracks
		SET fpcalc_hash = CASE WHEN $3 <> '' THEN $3 ELSE fpcalc_hash END,
		    fpcalc_done = fpcalc_done OR $4,
		    acoustid_done = acoustid_done OR $5,
		    match_done = match_done OR $6,
		    acoustid_score = GREATEST(acoustid_score, $7),
		    recording_mbid = CASE WHEN $8 <> '' THEN $8 ELSE recording_mbid END,
		    release_mbid = CASE WHEN $9 <> '' THEN $9 ELSE release_mbid END,
		    release_group_mbid = CASE WHEN $10 <> '' THEN $10 ELSE release_group_mbid END,
		    release_track_mbid = CASE WHEN $11 <> '' THEN $11 ELSE release_track_mbid END,
		    updated_at = NOW()
		WHERE session_id = $1 AND relpath = $2`,
		sessionID, relPath, fpcalcHash, fpcalcDone, acoustidDone, matchDone, score,
		recMBID, relMBID, rgMBID, rtMBID,
	)
	if err != nil {
		return fmt.Errorf("update upload track match state %s/%s: %w", sessionID, relPath, err)
	}
	return nil
}

func (r *pgUploadRepo) ResetFailedTracksForRetry(ctx context.Context, sessionID string) (int64, error) {
	if r.db == nil || sessionID == "" {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE upload_session_tracks
		SET import_state = 'pending', last_error = '', retry_at = NULL, updated_at = NOW()
		WHERE session_id = $1 AND import_state = 'failed'`, sessionID)
	if err != nil {
		return 0, fmt.Errorf("reset failed upload tracks %s: %w", sessionID, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
