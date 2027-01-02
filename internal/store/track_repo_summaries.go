package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const defaultSummaryRefreshTimeout = 2 * time.Minute

func (r *pgTrackRepo) GetStatsSummary(ctx context.Context) (StatsSummaryRow, error) {
	if r.db == nil {
		return StatsSummaryRow{}, nil
	}
	var out StatsSummaryRow
	var albCnt, artCnt int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_album_summaries`).Scan(&albCnt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("get stats album summary count: %w", err)
	}
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_artist_summaries`).Scan(&artCnt); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("get stats artist summary count: %w", err)
	}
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
		return `WHERE LOWER(COALESCE(m.format, '')) IN ('flac','alac','wav','aiff','aif','wv','ape','dsf','dff')`
	case "missing_lyrics":
		return `WHERE lt.lyric_status IS NULL OR lt.lyric_status IN ('', 'not_found')`
	case "missing_mbid":
		return `WHERE lt.ignore_mb_matching = FALSE AND (lt.release_mbid IS NULL OR lt.recording_mbid IS NULL)`
	case "read_only":
		return `WHERE lt.read_only = TRUE`
	case "below_cutoff":
		if excludeStandardLossless {
			return `WHERE lt.ignore_cutoff = FALSE AND NOT (LOWER(COALESCE(m.format, '')) IN ('flac','wav','alac','aiff') AND COALESCE(m.bit_depth, 0) IN (0, 16, 24))`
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
			r.total_tracks,
			r.read_only_tracks,
			GREATEST(0, r.total_tracks - r.read_only_tracks),
			(SELECT COUNT(*) FROM library_album_summaries),
			(SELECT COUNT(*) FROM library_artist_summaries),
			(SELECT COUNT(*) FROM library_genre_summaries)
		FROM library_stats_rollup r
		WHERE r.id = 1`).Scan(
		&s.TrackCount, &s.ReadOnlyCnt, &s.WritableCnt, &s.AlbumCount, &s.ArtistCount, &s.GenreCount,
	)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.db.QueryRowContext(ctx, `
			SELECT
				(SELECT COUNT(*) FROM library_tracks),
				(SELECT COUNT(*) FROM library_tracks WHERE read_only),
				(SELECT COUNT(*) FROM library_tracks WHERE NOT read_only),
				(SELECT COUNT(*) FROM library_album_summaries),
				(SELECT COUNT(*) FROM library_artist_summaries),
				(SELECT COUNT(*) FROM library_genre_summaries)`).Scan(
			&s.TrackCount, &s.ReadOnlyCnt, &s.WritableCnt, &s.AlbumCount, &s.ArtistCount, &s.GenreCount,
		)
	}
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
				bgCtx, cancel := context.WithTimeout(baseCtx, defaultSummaryRefreshTimeout)
				defer cancel()
				if err := bgRepo.RefreshLibrarySummaries(bgCtx); err != nil {
					log.Printf("WARN background library summary refresh failed: %v", err)
				}
			})
			return nil
		}
	}
	return r.RefreshLibrarySummaries(ctx)
}

// summaryRefreshAdvisoryLockKey serializes concurrent summary rollups so two
// READ COMMITTED transactions cannot race on DELETE + INSERT (23505).
const summaryRefreshAdvisoryLockKey int64 = 7249182734

func refreshLibrarySummariesTx(ctx context.Context, tx dbConn) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, summaryRefreshAdvisoryLockKey); err != nil {
		return fmt.Errorf("lock library summary refresh: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE _covered_album_keys ON COMMIT DROP AS
		SELECT album_key FROM library_album_summaries WHERE has_cover = TRUE`); err != nil {
		return fmt.Errorf("snapshot covered album keys: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE _lib_summary_base ON COMMIT DROP AS
		SELECT
			lt.id, lt.path, lt.release_mbid, lt.artist_credit, lt.album_title,
			lt.disc_number, lt.duration_ms, lt.read_only, lt.ignore_cutoff,
			lt.lyric_status, lt.starred, lt.created_at,
			COALESCE(m.release_group_mbid, '') AS release_group_mbid,
			COALESCE(m.album_artist, '') AS album_artist,
			COALESCE(m.year, 0) AS year,
			COALESCE(m.bitrate_kbps, 0) AS bitrate_kbps,
			COALESCE(m.bit_depth, 0) AS bit_depth,
			COALESCE(m.sample_rate, 0) AS sample_rate,
			COALESCE(m.size_bytes, 0) AS size_bytes,
			COALESCE(m.format, '') AS format,
			COALESCE(m.genres, '') AS genres,
			COALESCE(m.ctime, lt.created_at) AS ctime
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path`); err != nil {
		return fmt.Errorf("build summary base temp table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		TRUNCATE TABLE
			library_album_summaries,
			library_artist_summaries,
			library_genre_summaries,
			library_quality_summaries,
			library_stats_rollup`); err != nil {
		return fmt.Errorf("truncate library summary tables: %w", err)
	}
	if err := refreshAlbumSummariesTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO library_artist_summaries (artist_key, name, album_count, track_count, created_at, ctime)
		SELECT
			LOWER(COALESCE(NULLIF(album_artist, ''), NULLIF(artist_credit, ''), 'Unknown Artist')) AS artist_key,
			MIN(COALESCE(NULLIF(album_artist, ''), NULLIF(artist_credit, ''), 'Unknown Artist')),
			COUNT(DISTINCT COALESCE(release_mbid::text, album_title))::int,
			COUNT(*)::int,
			MAX(created_at),
			MAX(ctime)
		FROM _lib_summary_base
		GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_artist_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO library_genre_summaries (name, album_count, track_count)
		SELECT
			TRIM(g) AS name,
			COUNT(DISTINCT COALESCE(release_mbid::text, album_title))::int,
			COUNT(*)::int
		FROM _lib_summary_base
		CROSS JOIN LATERAL string_to_table(replace(genres, ';', ','), ',') AS g
		WHERE genres <> '' AND TRIM(g) <> ''
		GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_genre_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO library_quality_summaries (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff, track_count, total_bytes)
		SELECT
			LOWER(COALESCE(NULLIF(format, ''), '')),
			bitrate_kbps,
			bit_depth,
			sample_rate,
			COALESCE(ignore_cutoff, FALSE),
			COUNT(*)::int,
			COALESCE(SUM(size_bytes), 0)::bigint
		FROM _lib_summary_base
		GROUP BY 1, 2, 3, 4, 5`); err != nil {
		return fmt.Errorf("refresh library_quality_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO library_stats_rollup (
			id, total_tracks, total_bytes, total_duration_ms,
			lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks, read_only_tracks
		)
		SELECT
			1,
			COUNT(*)::int,
			COALESCE(SUM(size_bytes), 0)::bigint,
			COALESCE(SUM(COALESCE(duration_ms, 0)), 0)::bigint,
			COUNT(*) FILTER (WHERE LOWER(format) IN ('flac', 'wav', 'alac'))::int,
			COUNT(*) FILTER (WHERE LOWER(format) NOT IN ('', 'flac', 'wav', 'alac'))::int,
			COUNT(*) FILTER (WHERE lyric_status = 'synced')::int,
			COUNT(*) FILTER (WHERE lyric_status = 'plain')::int,
			COUNT(*) FILTER (WHERE starred = TRUE)::int,
			COUNT(*) FILTER (WHERE read_only = TRUE)::int
		FROM _lib_summary_base`); err != nil {
		return fmt.Errorf("refresh library_stats_rollup: %w", err)
	}
	return nil
}

func refreshAlbumSummariesTx(ctx context.Context, tx dbConn) error {
	if _, err := tx.ExecContext(ctx, `
		WITH album_agg AS (
			SELECT
				CASE
					WHEN release_mbid IS NOT NULL THEN 'rel:' || release_mbid::text
					ELSE 'dir:' || (CASE WHEN strpos(path, '/') > 0 THEN left(path, length(path) - strpos(reverse(path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(album_title, ''), 'Unknown Album'))
				END AS album_key,
				MIN(id) AS first_track_id,
				MIN(path) AS first_track_path,
				COALESCE(MAX(release_mbid::text), '') AS release_mbid,
				COALESCE(MAX(release_group_mbid), '') AS release_group_mbid,
				COALESCE(NULLIF(MAX(NULLIF(album_artist, '')), ''), NULLIF(MAX(artist_credit), ''), 'Unknown Artist') AS album_artist,
				COALESCE(NULLIF(MAX(album_title), ''), 'Unknown Album') AS title,
				COALESCE(MAX(year), 0) AS year,
				COUNT(*)::int AS track_count,
				GREATEST(1, COUNT(DISTINCT NULLIF(disc_number, 0)))::int AS disc_count,
				BOOL_AND(read_only) AS read_only,
				COALESCE(MAX(bitrate_kbps), 0) AS bitrate_kbps,
				COALESCE(MAX(bit_depth), 0) AS bit_depth,
				COALESCE(MAX(sample_rate), 0) AS sample_rate,
				MAX(created_at) AS created_at,
				MAX(ctime) AS ctime
			FROM _lib_summary_base
			GROUP BY 1
		)
		INSERT INTO library_album_summaries (
			album_key, first_track_id, first_track_path, release_mbid, release_group_mbid,
			album_artist, title, year, track_count, disc_count, read_only,
			bitrate_kbps, bit_depth, sample_rate, created_at, ctime, has_cover
		)
		SELECT
			a.album_key, a.first_track_id, a.first_track_path, a.release_mbid, a.release_group_mbid,
			a.album_artist, a.title, a.year, a.track_count, a.disc_count, a.read_only,
			a.bitrate_kbps, a.bit_depth, a.sample_rate, a.created_at, a.ctime,
			EXISTS (SELECT 1 FROM _covered_album_keys c WHERE c.album_key = a.album_key)
		FROM album_agg a
		ON CONFLICT (album_key) DO UPDATE SET
			first_track_id = EXCLUDED.first_track_id,
			first_track_path = EXCLUDED.first_track_path,
			release_mbid = EXCLUDED.release_mbid,
			release_group_mbid = EXCLUDED.release_group_mbid,
			album_artist = EXCLUDED.album_artist,
			title = EXCLUDED.title,
			year = EXCLUDED.year,
			track_count = EXCLUDED.track_count,
			disc_count = EXCLUDED.disc_count,
			read_only = EXCLUDED.read_only,
			bitrate_kbps = EXCLUDED.bitrate_kbps,
			bit_depth = EXCLUDED.bit_depth,
			sample_rate = EXCLUDED.sample_rate,
			created_at = EXCLUDED.created_at,
			ctime = EXCLUDED.ctime,
			has_cover = EXCLUDED.has_cover`); err != nil {
		return fmt.Errorf("refresh library_album_summaries: %w", err)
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

func (r *pgTrackRepo) GetStorageTotals(ctx context.Context) (StorageTotals, error) {
	if r.db == nil {
		return StorageTotals{}, nil
	}
	var out StorageTotals
	err := r.db.QueryRowContext(ctx, `
		WITH base AS (
			SELECT
				COUNT(*)::int AS track_count,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint AS total_bytes
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
		),
		albums AS (
			SELECT COUNT(*)::int AS album_count FROM (
				SELECT 1
				FROM library_tracks lt
				GROUP BY CASE
					WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
					ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
				END
			) a
		),
		artists AS (
			SELECT COUNT(*)::int AS artist_count FROM (
				SELECT 1
				FROM library_tracks lt
				LEFT JOIN library_track_meta m ON m.path = lt.path
				GROUP BY LOWER(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist'))
			) ar
		)
		SELECT b.total_bytes, b.track_count, a.album_count, ar.artist_count
		FROM base b, albums a, artists ar`).
		Scan(&out.TotalBytes, &out.TrackCount, &out.AlbumCount, &out.ArtistCount)
	if err != nil {
		return out, fmt.Errorf("GetStorageTotals: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListTopArtistsBySize(ctx context.Context, limit int) ([]ArtistStorageRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			LOWER(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')) AS artist_key,
			MIN(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')) AS artist_name,
			COALESCE(MAX(NULLIF(m.album_artist_mbid, '')), MAX(NULLIF(m.artist_mbid, '')), '') AS artist_mbid,
			COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint AS total_bytes,
			COUNT(DISTINCT CASE
				WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
				ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
			END)::int AS album_count,
			COUNT(*)::int AS track_count,
			COALESCE(MODE() WITHIN GROUP (ORDER BY LOWER(NULLIF(m.format, ''))), '') AS dominant_format,
			COALESCE(MAX(COALESCE(m.bit_depth, 0)), 0)::int AS max_bit_depth,
			COALESCE(MAX(COALESCE(m.sample_rate, 0)), 0)::int AS max_sample_rate,
			COALESCE(MAX(COALESCE(m.bitrate_kbps, 0)), 0)::int AS max_bitrate_kbps
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		GROUP BY 1
		ORDER BY total_bytes DESC, track_count DESC, artist_name ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("ListTopArtistsBySize: %w", err)
	}
	defer rows.Close()
	var out []ArtistStorageRow
	for rows.Next() {
		var row ArtistStorageRow
		if err := rows.Scan(
			&row.ArtistKey, &row.Name, &row.ArtistMBID,
			&row.TotalBytes, &row.AlbumCount, &row.TrackCount,
			&row.DominantFormat, &row.MaxBitDepth, &row.MaxSampleRate, &row.MaxBitrateKbps,
		); err != nil {
			return nil, fmt.Errorf("scan artist storage row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artist storage rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListTopAlbumsBySize(ctx context.Context, limit int) ([]AlbumStorageRow, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			CASE
				WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
				ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
			END AS album_key,
			COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album') AS title,
			COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist') AS album_artist,
			COALESCE(MAX(NULLIF(m.album_artist_mbid, '')), MAX(NULLIF(m.artist_mbid, '')), '') AS artist_mbid,
			COALESCE(MAX(lt.release_mbid::text), '') AS release_mbid,
			COALESCE(MAX(NULLIF(m.release_group_mbid, '')), '') AS release_group_mbid,
			MIN(lt.id)::bigint AS first_track_id,
			COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint AS total_bytes,
			COUNT(*)::int AS track_count,
			COALESCE(MODE() WITHIN GROUP (ORDER BY LOWER(NULLIF(m.format, ''))), '') AS format,
			COALESCE(MAX(COALESCE(m.bit_depth, 0)), 0)::int AS bit_depth,
			COALESCE(MAX(COALESCE(m.sample_rate, 0)), 0)::int AS sample_rate,
			COALESCE(MAX(COALESCE(m.bitrate_kbps, 0)), 0)::int AS bitrate_kbps,
			COALESCE(MIN(CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END), '') AS dir_path,
			BOOL_AND(lt.read_only) AS read_only
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		GROUP BY 1
		ORDER BY total_bytes DESC, track_count DESC, title ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("ListTopAlbumsBySize: %w", err)
	}
	defer rows.Close()
	var out []AlbumStorageRow
	for rows.Next() {
		var row AlbumStorageRow
		if err := rows.Scan(
			&row.AlbumKey, &row.Title, &row.AlbumArtist, &row.ArtistMBID,
			&row.ReleaseMBID, &row.ReleaseGroupMBID, &row.FirstTrackID,
			&row.TotalBytes, &row.TrackCount, &row.Format,
			&row.BitDepth, &row.SampleRate, &row.BitrateKbps,
			&row.DirPath, &row.ReadOnly,
		); err != nil {
			return nil, fmt.Errorf("scan album storage row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate album storage rows: %w", err)
	}
	return out, nil
}
