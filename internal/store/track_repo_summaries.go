package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

func (r *pgTrackRepo) GetStatsSummary(ctx context.Context) (StatsSummaryRow, error) {
	if r.db == nil {
		return StatsSummaryRow{}, nil
	}
	var out StatsSummaryRow
	var albCnt, artCnt int64
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_album_summaries`).Scan(&albCnt)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_artist_summaries`).Scan(&artCnt)
	if albCnt > 0 && artCnt > 0 {
		err := r.db.QueryRowContext(ctx, `
			SELECT total_tracks, total_bytes, total_duration_ms,
			       lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks
			FROM library_stats_rollup
			WHERE id = 1`).
			Scan(&out.TotalTracks, &out.TotalBytes, &out.TotalDuration,
				&out.LosslessTracks, &out.LossyTracks, &out.SyncedLyrics, &out.PlainLyrics, &out.StarredTracks)
		if err == nil {
			out.TotalAlbums = int(albCnt)
			out.TotalArtists = int(artCnt)
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, fmt.Errorf("get stats summary rollup: %w", err)
		}
	}
	err := r.db.QueryRowContext(ctx, `
		WITH base AS (
			SELECT
				COUNT(*) AS total_tracks,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0) AS total_bytes,
				COALESCE(SUM(COALESCE(lt.duration_ms, 0)), 0) AS total_duration_ms,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac')) AS lossless_tracks,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) NOT IN ('', 'flac', 'wav', 'alac')) AS lossy_tracks,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'synced') AS synced_lyrics,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'plain') AS plain_lyrics,
				COUNT(*) FILTER (WHERE lt.starred = TRUE) AS starred_tracks
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
		),
		albums AS (
			SELECT COUNT(*) AS total_albums FROM (
				SELECT 1
				FROM library_tracks lt
				GROUP BY COALESCE(lt.release_mbid::text, COALESCE(NULLIF(lt.album_title, ''), lt.path))
			) a
		),
		artists AS (
			SELECT COUNT(*) AS total_artists FROM (
				SELECT 1
				FROM library_tracks lt
				LEFT JOIN library_track_meta m ON m.path = lt.path
				GROUP BY LOWER(COALESCE(NULLIF(m.album_artist, ''), COALESCE(NULLIF(lt.artist_credit, ''), 'Unknown Artist')))
			) ar
		)
		SELECT b.total_tracks, a.total_albums, ar.total_artists,
		       b.total_bytes, b.total_duration_ms, b.lossless_tracks,
		       b.lossy_tracks, b.synced_lyrics, b.plain_lyrics, b.starred_tracks
		FROM base b, albums a, artists ar`).
		Scan(&out.TotalTracks, &out.TotalAlbums, &out.TotalArtists, &out.TotalBytes, &out.TotalDuration,
			&out.LosslessTracks, &out.LossyTracks, &out.SyncedLyrics, &out.PlainLyrics, &out.StarredTracks)
	if err != nil {
		return out, fmt.Errorf("get stats summary: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListGenreCounts(ctx context.Context) (map[string]int, error) {
	out := make(map[string]int)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT name, track_count FROM library_genre_summaries`)
	if err != nil {
		return out, fmt.Errorf("ListGenreCounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var genre string
		var cnt int
		if rows.Scan(&genre, &cnt) == nil && genre != "" {
			out[genre] += cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate track rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListFormatCounts(ctx context.Context) (map[string]int, error) {
	out := make(map[string]int)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(format, ''), 'unknown'), SUM(track_count)::int
		FROM library_quality_summaries
		GROUP BY 1`)
	if err != nil {
		return out, fmt.Errorf("ListFormatCounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		var cnt int
		if rows.Scan(&f, &cnt) == nil && f != "" {
			out[f] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quality rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListQualityCounts(ctx context.Context) ([]QualityCountRow, error) {
	return r.listQualityCounts(ctx, false)
}

func (r *pgTrackRepo) ListUpgradeableQualityCounts(ctx context.Context) ([]QualityCountRow, error) {
	return r.listQualityCounts(ctx, true)
}

func (r *pgTrackRepo) listQualityCounts(ctx context.Context, onlyUpgradeable bool) ([]QualityCountRow, error) {
	if r.db == nil {
		return nil, nil
	}
	where := ""
	if onlyUpgradeable {
		where = "WHERE NOT ignore_cutoff"
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT format, bitrate_kbps, bit_depth, sample_rate, SUM(track_count)::int
		FROM library_quality_summaries
		`+where+`
		GROUP BY 1, 2, 3, 4`)
	if err != nil {
		return nil, fmt.Errorf("ListQualityCounts: %w", err)
	}
	defer rows.Close()
	var out []QualityCountRow
	for rows.Next() {
		var row QualityCountRow
		if rows.Scan(&row.Format, &row.BitrateKbps, &row.BitDepth, &row.SampleRate, &row.Count) == nil {
			out = append(out, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quality counts: %w", err)
	}
	return out, nil
}

func smartViewWhereClause(smartView string, excludeStandardLossless bool) string {
	switch strings.ToLower(strings.TrimSpace(smartView)) {
	case "lossless":
		return `WHERE (LOWER(COALESCE(NULLIF(m.format, ''), '')) IN ('flac','alac','wav','aiff','aif','wv','ape','dsf','dff') OR LOWER(lt.path) LIKE '%.flac' OR LOWER(lt.path) LIKE '%.wav' OR LOWER(lt.path) LIKE '%.alac' OR LOWER(lt.path) LIKE '%.aiff' OR LOWER(lt.path) LIKE '%.aif' OR LOWER(lt.path) LIKE '%.wv' OR LOWER(lt.path) LIKE '%.ape' OR LOWER(lt.path) LIKE '%.dsf' OR LOWER(lt.path) LIKE '%.dff')`
	case "missing_lyrics":
		return `WHERE COALESCE(lt.lyric_status, '') IN ('', 'not_found')`
	case "missing_mbid":
		return `WHERE lt.ignore_mb_matching = FALSE AND (COALESCE(lt.release_mbid::text, '') = '' OR COALESCE(lt.recording_mbid::text, '') = '')`
	case "read_only":
		return `WHERE lt.read_only = TRUE`
	case "below_cutoff":
		if excludeStandardLossless {
			return `WHERE lt.ignore_cutoff = FALSE AND NOT ((LOWER(lt.path) LIKE '%.flac' OR LOWER(lt.path) LIKE '%.wav' OR LOWER(lt.path) LIKE '%.alac' OR LOWER(lt.path) LIKE '%.aiff') AND COALESCE(m.bit_depth, 0) IN (0, 16, 24))`
		}
		return `WHERE lt.ignore_cutoff = FALSE`
	default:
		return ""
	}
}

func (r *pgTrackRepo) CountSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	where := smartViewWhereClause(smartView, excludeStandardLossless)
	var cnt int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) `+trackFromJoin+` `+where).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("CountSmartViewTracks(%s): %w", smartView, err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error) {
	if r.db == nil {
		return nil, nil
	}
	where := smartViewWhereClause(smartView, excludeStandardLossless)
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	tail := where + " ORDER BY lt.id DESC LIMIT $1 OFFSET $2"
	return r.queryTracks(ctx, "ListSmartViewTracks", tail, limit, offset)
}

func (r *pgTrackRepo) GetLibraryStatsSummary(ctx context.Context) (LibraryStatsSummary, error) {
	if r.db == nil {
		return LibraryStatsSummary{}, nil
	}
	var s LibraryStatsSummary
	err := r.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM library_tracks),
			(SELECT COUNT(*) FROM library_tracks WHERE read_only),
			(SELECT COUNT(*) FROM library_tracks WHERE NOT read_only),
			(SELECT COUNT(*) FROM library_album_summaries),
			(SELECT COUNT(*) FROM library_artist_summaries),
			(SELECT COUNT(*) FROM library_genre_summaries)`).Scan(
		&s.TrackCount, &s.ReadOnlyCnt, &s.WritableCnt, &s.AlbumCount, &s.ArtistCount, &s.GenreCount,
	)
	if err != nil {
		return s, fmt.Errorf("GetLibraryStatsSummary: %w", err)
	}
	return s, nil
}

func (r *pgTrackRepo) RefreshLibrarySummaries(ctx context.Context) error {
	if r.db == nil {
		return nil
	}
	if r.inTx != nil && r.pendingSummaryRefresh != nil && r.summarySched != nil && r.rawDB != nil {
		r.pendingSummaryRefresh.Store(true)
		return nil
	}
	return r.runTx(ctx, "RefreshLibrarySummaries", func(tx dbConn) error {
		return refreshLibrarySummariesTx(ctx, tx)
	})
}

func (r *pgTrackRepo) refreshSummariesIfStandalone(ctx context.Context) error {
	if r == nil || r.db == nil || r.inTx != nil {
		return nil
	}
	if r.summarySched != nil && r.rawDB != nil {
		var totalTracks int
		if err := r.rawDB.QueryRowContext(ctx, `SELECT COALESCE((SELECT total_tracks FROM library_stats_rollup WHERE id = 1), 0)`).Scan(&totalTracks); err == nil && totalTracks >= 5000 {
			bgRepo := &pgTrackRepo{db: r.rawDB, rawDB: r.rawDB, librarySeq: r.librarySeq}
			baseCtx := context.WithoutCancel(ctx)
			r.summarySched.schedule(func() {
				bgCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
				defer cancel()
				_ = bgRepo.RefreshLibrarySummaries(bgCtx)
			})
			return nil
		}
	}
	return r.RefreshLibrarySummaries(ctx)
}

func loadCoveredAlbumKeys(ctx context.Context, tx dbConn) []string {
	kRows, kErr := tx.QueryContext(ctx, `SELECT album_key FROM library_album_summaries WHERE has_cover = TRUE`)
	if kErr != nil {
		return nil
	}
	defer kRows.Close()
	var coveredKeys []string
	for kRows.Next() {
		var k string
		if kRows.Scan(&k) == nil && k != "" {
			coveredKeys = append(coveredKeys, k)
		}
	}
	if err := kRows.Err(); err != nil {
		return nil
	}
	return coveredKeys
}

func refreshLibrarySummariesTx(ctx context.Context, tx dbConn) error {
	coveredKeys := loadCoveredAlbumKeys(ctx, tx)
	for _, tbl := range []string{
		"library_album_summaries",
		"library_artist_summaries",
		"library_genre_summaries",
		"library_quality_summaries",
		"library_stats_rollup",
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl); err != nil {
			return fmt.Errorf("clear %s: %w", tbl, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_album_summaries (
				album_key, first_track_id, first_track_path, release_mbid, release_group_mbid,
				album_artist, title, year, track_count, disc_count, read_only,
				bitrate_kbps, bit_depth, sample_rate, created_at, ctime
			)
			SELECT
				CASE
					WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
					ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
				END AS album_key,
				MIN(lt.id),
				MIN(lt.path),
				COALESCE(MAX(lt.release_mbid::text), ''),
				COALESCE(MAX(m.release_group_mbid), ''),
				COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist'),
				COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album'),
				COALESCE(MAX(m.year), 0),
				COUNT(*)::int,
				GREATEST(1, COUNT(DISTINCT NULLIF(lt.disc_number, 0)))::int,
				BOOL_AND(lt.read_only),
				COALESCE(MAX(m.bitrate_kbps), 0),
				COALESCE(MAX(m.bit_depth), 0),
				COALESCE(MAX(m.sample_rate), 0),
				MAX(lt.created_at),
				MAX(COALESCE(m.ctime, lt.created_at))
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_album_summaries: %w", err)
	}
	if len(coveredKeys) > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE library_album_summaries SET has_cover = TRUE WHERE album_key = ANY($1)`, pq.Array(coveredKeys)); err != nil {
			return fmt.Errorf("restore album cover presence: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_artist_summaries (artist_key, name, album_count, track_count, created_at, ctime)
			SELECT
				LOWER(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')) AS artist_key,
				MIN(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')),
				COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
				COUNT(*)::int,
				MAX(lt.created_at),
				MAX(COALESCE(m.ctime, lt.created_at))
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_artist_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_genre_summaries (name, album_count, track_count)
			SELECT
				TRIM(g) AS name,
				COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
				COUNT(*)::int
			FROM library_tracks lt
			JOIN library_track_meta m ON m.path = lt.path
			CROSS JOIN LATERAL string_to_table(replace(m.genres, ';', ','), ',') AS g
			WHERE m.genres <> '' AND TRIM(g) <> ''
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_genre_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_quality_summaries (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff, track_count, total_bytes)
			SELECT
				LOWER(COALESCE(NULLIF(m.format, ''), '')),
				COALESCE(m.bitrate_kbps, 0),
				COALESCE(m.bit_depth, 0),
				COALESCE(m.sample_rate, 0),
				COALESCE(lt.ignore_cutoff, FALSE),
				COUNT(*)::int,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1, 2, 3, 4, 5`); err != nil {
		return fmt.Errorf("refresh library_quality_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_stats_rollup (
				id, total_tracks, total_bytes, total_duration_ms,
				lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks
			)
			SELECT
				1,
				COUNT(*)::int,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint,
				COALESCE(SUM(COALESCE(lt.duration_ms, 0)), 0)::bigint,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac'))::int,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) NOT IN ('', 'flac', 'wav', 'alac'))::int,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'synced')::int,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'plain')::int,
				COUNT(*) FILTER (WHERE lt.starred = TRUE)::int
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path`); err != nil {
		return fmt.Errorf("refresh library_stats_rollup: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) AnalyzeLibraryTables(ctx context.Context) error {
	if r.db == nil {
		return nil
	}
	if err := r.RefreshLibrarySummaries(ctx); err != nil {
		return err
	}
	for _, tbl := range []string{"library_tracks", "library_track_meta", "releases", "library_album_summaries", "library_artist_summaries", "library_genre_summaries", "library_quality_summaries", "library_stats_rollup"} {
		if _, err := r.db.ExecContext(ctx, `ANALYZE `+tbl); err != nil {
			return fmt.Errorf("analyze %s: %w", tbl, err)
		}
	}
	return nil
}
