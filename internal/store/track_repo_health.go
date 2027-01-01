package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

func (r *pgTrackRepo) ListTracksNeedingLyrics(ctx context.Context, retryAfter time.Duration, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-retryAfter)
	return r.queryTracks(ctx, "ListTracksNeedingLyrics", `
		WHERE lt.read_only = FALSE
		  AND (lt.lyric_status IS NULL OR (lt.lyric_status = 'not_found' AND (lt.lyric_checked_at IS NULL OR lt.lyric_checked_at < $1)))
		ORDER BY lt.id ASC
		LIMIT $2`, cutoff, limit)
}

func (r *pgTrackRepo) ListTracksForLyricsUpgrade(ctx context.Context, cooldown time.Duration, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-cooldown)
	return r.queryTracks(ctx, "ListTracksForLyricsUpgrade", `
		JOIN track_lyrics_meta tlm ON tlm.path = lt.path
		WHERE lt.read_only = FALSE
		  AND tlm.lyric_tier IN ('none', 'plain', 'synced')
		  AND (tlm.last_upgrade_attempt_at IS NULL OR tlm.last_upgrade_attempt_at < $1)
		ORDER BY lt.id ASC
		LIMIT $2`, cutoff, limit)
}

func (r *pgTrackRepo) CountMissingMBID(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks WHERE (release_mbid IS NULL OR recording_mbid IS NULL) AND ignore_mb_matching = FALSE`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count tracks: %w", err)
	}
	return n, nil
}

func (r *pgTrackRepo) ListTracksWithMissingTags(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksWithMissingTagsPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksWithMissingTags(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM library_tracks lt
		WHERE lt.artist_credit IN ('', 'Unknown Artist')
		   OR lt.album_title IN ('', 'Unknown Album')
		   OR lt.track_number <= 0`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks with missing tags: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksWithMissingTagsPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksWithMissingTagsPage", `
		WHERE lt.artist_credit IN ('', 'Unknown Artist')
		   OR lt.album_title IN ('', 'Unknown Album')
		   OR lt.track_number <= 0
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) ListTracksWithZeroDuration(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksWithZeroDurationPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksWithZeroDuration(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
			SELECT id FROM library_tracks WHERE duration_ms IS NULL OR duration_ms <= 0
			UNION
			SELECT lt.id FROM library_tracks lt
			JOIN library_track_meta m ON m.path = lt.path
			WHERE m.probe_status IN ('corrupt', 'unreadable')
		) u`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks with zero duration: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksWithZeroDurationPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if r.db == nil {
		return nil, nil
	}
	q := `
		WITH bad_ids AS (
			SELECT lt.id FROM library_tracks lt WHERE lt.duration_ms IS NULL OR lt.duration_ms <= 0
			UNION
			SELECT lt.id FROM library_tracks lt
			JOIN library_track_meta m ON m.path = lt.path
			WHERE m.probe_status IN ('corrupt', 'unreadable')
		)
		SELECT ` + trackSelectCols + `
		FROM bad_ids b
		JOIN library_tracks lt ON lt.id = b.id
		LEFT JOIN library_track_meta m ON m.path = lt.path
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`
	rows, err := r.db.QueryContext(ctx, q, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("ListTracksWithZeroDurationPage: %w", err)
	}
	defer rows.Close()
	return scanTrackRows(rows)
}

func (r *pgTrackRepo) ListTracksMissingReleaseMBID(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksMissingReleaseMBIDPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksMissingReleaseMBID(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM library_tracks lt
		WHERE lt.release_mbid IS NULL
		  AND lt.ignore_mb_matching = FALSE`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks missing release mbid: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksMissingReleaseMBIDPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksMissingReleaseMBIDPage", `
		WHERE lt.release_mbid IS NULL
		  AND lt.ignore_mb_matching = FALSE
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) ListTracksMissingReleaseMBIDDismissedPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksMissingReleaseMBIDDismissedPage", `
		WHERE lt.release_mbid IS NULL
		  AND lt.ignore_mb_matching = TRUE
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) CountAlbumsMissingCover(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_album_summaries WHERE has_cover = FALSE`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count albums missing cover: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListAlbumsMissingCoverPage(ctx context.Context, limit, offset int) ([]AlbumPageRow, error) {
	if r.db == nil {
		return nil, nil
	}
	limit = clampPageLimit(limit, 50, 500)
	offset = max(0, offset)
	rows, err := r.db.QueryContext(ctx, `
		SELECT first_track_id, first_track_path, release_mbid, release_group_mbid,
		       album_artist, title, year, track_count, disc_count, read_only,
		       bitrate_kbps, bit_depth, sample_rate, created_at, ctime
		FROM library_album_summaries
		WHERE has_cover = FALSE
		ORDER BY LOWER(album_artist) ASC, LOWER(title) ASC
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("ListAlbumsMissingCoverPage: %w", err)
	}
	defer rows.Close()
	out, _, err := scanAlbumPageRows(rows, "ListAlbumsMissingCoverPage", false)
	return out, err
}

func (r *pgTrackRepo) SetAlbumCoverPresenceByDirs(ctx context.Context, dirsWithCover []string) error {
	if r.db == nil {
		return nil
	}
	if len(dirsWithCover) == 0 {
		return nil
	}
	clean := make([]string, 0, len(dirsWithCover))
	for _, d := range dirsWithCover {
		trimmed := strings.TrimRight(strings.TrimSpace(d), "/")
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_album_summaries
		SET has_cover = TRUE
		WHERE has_cover = FALSE
		  AND CASE WHEN strpos(first_track_path, '/') > 0 THEN left(first_track_path, length(first_track_path) - strpos(reverse(first_track_path), '/')) ELSE '' END = ANY($1)`,
		pq.Array(clean))
	if err != nil {
		return fmt.Errorf("SetAlbumCoverPresenceByDirs: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) ClearAlbumCoverPresenceByDirs(ctx context.Context, dirsWithoutCover []string) error {
	if r.db == nil || len(dirsWithoutCover) == 0 {
		return nil
	}
	clean := make([]string, 0, len(dirsWithoutCover))
	for _, d := range dirsWithoutCover {
		trimmed := strings.TrimRight(strings.TrimSpace(d), "/")
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_album_summaries
		SET has_cover = FALSE
		WHERE has_cover = TRUE
		  AND CASE WHEN strpos(first_track_path, '/') > 0 THEN left(first_track_path, length(first_track_path) - strpos(reverse(first_track_path), '/')) ELSE '' END = ANY($1)`,
		pq.Array(clean))
	if err != nil {
		return fmt.Errorf("ClearAlbumCoverPresenceByDirs: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackFileSnapshot(ctx context.Context, path string, sizeBytes, mtimeNs int64) error {
	if r.db == nil || strings.TrimSpace(path) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_track_meta
		SET size_bytes = $2, mtime_ns = $3, updated_at = NOW()
		WHERE path = $1`, path, sizeBytes, mtimeNs)
	if err != nil {
		return fmt.Errorf("UpdateTrackFileSnapshot: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) ListAlbumDirReps(ctx context.Context) ([]LibraryTrackRow, []int, error) {
	if r.db == nil {
		return nil, nil, nil
	}
	q := `
		WITH dir_agg AS (
			SELECT CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END AS dir,
			       COUNT(*)::int AS track_count,
			       MIN(lt.id) AS first_id
			FROM library_tracks lt
			GROUP BY 1
		)
		SELECT ` + trackSelectCols + `, d.track_count
		FROM dir_agg d
		JOIN library_tracks lt ON lt.id = d.first_id
		LEFT JOIN library_track_meta m ON m.path = lt.path
		ORDER BY d.dir ASC`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("ListAlbumDirReps: %w", err)
	}
	defer rows.Close()
	var reps []LibraryTrackRow
	var counts []int
	for rows.Next() {
		var tr LibraryTrackRow
		var lca sql.NullTime
		var cnt int
		dests := append(trackScanDests(&tr, &lca), &cnt)
		if err := rows.Scan(dests...); err != nil {
			return nil, nil, fmt.Errorf("scan ListAlbumDirReps: %w", err)
		}
		finalizeScannedTrack(&tr, lca)
		reps = append(reps, tr)
		counts = append(counts, cnt)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate ListAlbumDirReps: %w", err)
	}
	return reps, counts, nil
}

func (r *pgTrackRepo) ListTracksCandidateCutoff(ctx context.Context, normQuery string, excludeStandardLossless bool) ([]LibraryTrackRow, error) {
	return r.ListTracksCandidateCutoffPage(ctx, normQuery, excludeStandardLossless, 0, 0)
}

func (r *pgTrackRepo) ListTracksCandidateCutoffPage(ctx context.Context, normQuery string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error) {
	conds, args := cutoffWhereConds(normQuery, excludeStandardLossless)
	tail := "WHERE " + strings.Join(conds, " AND ") + " ORDER BY lt.id ASC"
	if limit > 0 {
		if offset < 0 {
			offset = 0
		}
		args = append(args, limit, offset)
		tail += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	return r.queryTracks(ctx, "ListTracksCandidateCutoffPage", tail, args...)
}

func cutoffWhereConds(normQuery string, excludeLossless bool) ([]string, []any) {
	var conds []string
	var args []any
	conds = append(conds, "lt.ignore_cutoff = FALSE")
	if excludeLossless {
		conds = append(conds, `NOT (LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac', 'aiff'))`)
	}
	if q := strings.TrimSpace(normQuery); q != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(q))
		args = append(args, "%"+escaped+"%")
		conds = append(conds, fmt.Sprintf(`lt.search_norm LIKE $%d ESCAPE '\'`, len(args)))
	}
	return conds, args
}

// ListCutoffAlbumGroupsPage groups candidate cutoff tracks into albums in SQL,
// returning the requested page, total album group count, and total matching track count.
func (r *pgTrackRepo) ListCutoffAlbumGroupsPage(ctx context.Context, normQuery string, excludeLossless bool, limit, offset int) ([]CutoffAlbumGroupRow, int, int, error) {
	if r.db == nil {
		return nil, 0, 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	conds, args := cutoffWhereConds(normQuery, excludeLossless)
	where := "WHERE " + strings.Join(conds, " AND ")

	var totalAlbums, totalTracks int
	countSQL := `
		WITH grp AS (
			SELECT
				CASE
					WHEN lt.release_mbid IS NOT NULL THEN lt.release_mbid::text
					ELSE LOWER(COALESCE(NULLIF(TRIM(m.album_artist), ''), NULLIF(TRIM(lt.artist_credit), ''), 'Unknown Artist'))
					     || '||' ||
					     LOWER(COALESCE(NULLIF(TRIM(lt.album_title), ''), 'Unknown Album'))
				END AS album_key,
				COUNT(*)::int AS track_count
			` + trackFromJoin + ` ` + where + `
			GROUP BY 1
		)
		SELECT COUNT(*)::int, COALESCE(SUM(track_count), 0)::int FROM grp`
	if err := r.db.QueryRowContext(ctx, countSQL, args...).Scan(&totalAlbums, &totalTracks); err != nil {
		return nil, 0, 0, fmt.Errorf("count cutoff album groups: %w", err)
	}
	if totalAlbums == 0 {
		return nil, 0, 0, nil
	}

	pageArgs := append(append([]any(nil), args...), limit, offset)
	pageSQL := `
		WITH grouped AS (
			SELECT
				CASE
					WHEN lt.release_mbid IS NOT NULL THEN lt.release_mbid::text
					ELSE LOWER(COALESCE(NULLIF(TRIM(m.album_artist), ''), NULLIF(TRIM(lt.artist_credit), ''), 'Unknown Artist'))
					     || '||' ||
					     LOWER(COALESCE(NULLIF(TRIM(lt.album_title), ''), 'Unknown Album'))
				END AS album_key,
				COALESCE(MAX(lt.release_mbid::text), '') AS release_mbid,
				COALESCE(MAX(NULLIF(m.release_group_mbid, '')), '') AS release_group_mbid,
				COALESCE(NULLIF(MAX(NULLIF(TRIM(m.album_artist), '')), ''), NULLIF(MAX(TRIM(lt.artist_credit)), ''), 'Unknown Artist') AS artist_name,
				COALESCE(NULLIF(MAX(TRIM(lt.album_title)), ''), 'Unknown Album') AS album_title,
				MIN(lt.id)::bigint AS first_track_id,
				COUNT(*)::int AS track_count,
				ARRAY_AGG(lt.id ORDER BY lt.disc_number ASC, lt.track_number ASC, lt.id ASC) AS track_ids
			` + trackFromJoin + ` ` + where + `
			GROUP BY 1
		)
		SELECT album_key, release_mbid, release_group_mbid, artist_name, album_title, first_track_id, track_count, track_ids
		FROM grouped
		ORDER BY track_count DESC, LOWER(artist_name) ASC, LOWER(album_title) ASC
		LIMIT $` + fmt.Sprintf("%d", len(args)+1) + ` OFFSET $` + fmt.Sprintf("%d", len(args)+2)

	rows, err := r.db.QueryContext(ctx, pageSQL, pageArgs...)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list cutoff album groups page: %w", err)
	}
	defer rows.Close()

	var out []CutoffAlbumGroupRow
	for rows.Next() {
		var g CutoffAlbumGroupRow
		var ids pq.Int64Array
		if err := rows.Scan(
			&g.AlbumKey, &g.ReleaseMBID, &g.ReleaseGroupMBID,
			&g.ArtistName, &g.AlbumTitle, &g.FirstTrackID,
			&g.TrackCount, &ids,
		); err != nil {
			return nil, 0, 0, fmt.Errorf("scan cutoff album group: %w", err)
		}
		g.TrackIDs = []int64(ids)
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("iterate cutoff album groups: %w", err)
	}
	return out, totalAlbums, totalTracks, nil
}

func (r *pgTrackRepo) GetLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64) (string, string, bool) {
	if r.db == nil || strings.TrimSpace(path) == "" {
		return "", "", false
	}
	var gainDB, peak string
	err := r.db.QueryRowContext(ctx, `
		SELECT gain_db, peak FROM loudness_cache
		WHERE path = $1 AND size_bytes = $2 AND mtime_ns = $3`,
		path, sizeBytes, mtimeNs).Scan(&gainDB, &peak)
	if err != nil {
		return "", "", false
	}
	return gainDB, peak, gainDB != ""
}
