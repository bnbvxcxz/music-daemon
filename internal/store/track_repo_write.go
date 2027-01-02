package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

func (r *pgTrackRepo) updateSidecarPathsTx(ctx context.Context, tx dbConn, oldPath, newPath string) error {
	if oldPath == "" || newPath == "" || oldPath == newPath {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE track_lyrics_meta SET path = $2 WHERE path = $1`, oldPath, newPath); err != nil {
		return fmt.Errorf("update track_lyrics_meta path: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE loudness_cache SET path = $2 WHERE path = $1`, oldPath, newPath); err != nil {
		return fmt.Errorf("update loudness_cache path: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackPath(ctx context.Context, id int64, newPath string) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "update track path tx", func(tx dbConn) error {
		var oldPath string
		_ = tx.QueryRowContext(ctx, `SELECT path FROM library_tracks WHERE id = $1`, id).Scan(&oldPath)
		if _, err := tx.ExecContext(ctx, `UPDATE library_tracks SET path = $2, updated_at = NOW() WHERE id = $1`, id, newPath); err != nil {
			return fmt.Errorf("UpdateTrackPath: %w", err)
		}
		return r.updateSidecarPathsTx(ctx, tx, oldPath, newPath)
	}); err != nil {
		return err
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackPathByOldPath(ctx context.Context, oldPath, newPath string) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "update track path by old path tx", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `UPDATE library_tracks SET path = $2, updated_at = NOW() WHERE path = $1`, oldPath, newPath); err != nil {
			return fmt.Errorf("UpdateTrackPathByOldPath: %w", err)
		}
		return r.updateSidecarPathsTx(ctx, tx, oldPath, newPath)
	}); err != nil {
		return err
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackMetadata(ctx context.Context, id int64, artist, album, title string, disc, track int, releaseMBID, recordingMBID, searchNorm string) error {
	if r.db == nil {
		return nil
	}
	relArg := nullableUUIDVal(releaseMBID)
	recArg := nullableUUIDVal(recordingMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET artist_credit = $2,
		    album_title = $3,
		    track_title = $4,
		    disc_number = $5,
		    track_number = $6,
		    release_mbid = $7::uuid,
		    recording_mbid = $8::uuid,
		    search_norm = $9,
		    updated_at = NOW()
		WHERE id = $1`,
		id, artist, album, title, disc, track, relArg, recArg, searchNorm)
	if err != nil {
		return fmt.Errorf("UpdateTrackMetadata: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackTagsByPath(ctx context.Context, path, title, artist, album string, disc, track int, releaseMBID, recordingMBID string) error {
	if r.db == nil {
		return nil
	}
	relArg := nullableUUIDVal(releaseMBID)
	recArg := nullableUUIDVal(recordingMBID)
	searchNorm := domain.FoldSearchText(artist + " " + album + " " + title)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET track_title = $1, artist_credit = $2, album_title = $3,
		    disc_number = $4, track_number = $5,
		    release_mbid = $6::uuid, recording_mbid = $7::uuid,
		    search_norm = $8, updated_at = NOW()
		WHERE path = $9`,
		title, artist, album, disc, track,
		relArg, recArg, searchNorm, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackTagsByPath: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackPartialTags(ctx context.Context, trackID int64, title, artist, recordingMBID string, trackNum, discNum int) error {
	if r.db == nil {
		return nil
	}
	recArg := nullableUUIDVal(recordingMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET track_title = COALESCE(NULLIF($1, ''), track_title),
		    artist_credit = COALESCE(NULLIF($2, ''), artist_credit),
		    recording_mbid = COALESCE($3::uuid, recording_mbid),
		    track_number = CASE WHEN $5 > 0 THEN $5 ELSE track_number END,
		    disc_number = CASE WHEN $6 > 0 THEN $6 ELSE disc_number END,
		    search_norm = LOWER(TRIM(COALESCE(NULLIF($2, ''), artist_credit) || ' ' || COALESCE(album_title, '') || ' ' || COALESCE(NULLIF($1, ''), track_title))),
		    updated_at = NOW()
		WHERE id = $4`,
		title, artist, recArg, trackID, trackNum, discNum)
	if err != nil {
		return fmt.Errorf("UpdateTrackPartialTags: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) MatchTrackMBIDs(ctx context.Context, trackID int64, recordingMBID, releaseMBID string) error {
	if r.db == nil {
		return nil
	}
	recArg := nullableUUIDVal(recordingMBID)
	relArg := nullableUUIDVal(releaseMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET recording_mbid = COALESCE($1::uuid, recording_mbid),
		    release_mbid = COALESCE($2::uuid, release_mbid),
		    updated_at = NOW()
		WHERE id = $3`, recArg, relArg, trackID)
	if err != nil {
		return fmt.Errorf("MatchTrackMBIDs: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackReleaseMBIDByPath(ctx context.Context, path, releaseMBID string) error {
	return r.UpdateTrackReleaseAndGroupMBIDByPath(ctx, path, releaseMBID, "")
}

func (r *pgTrackRepo) UpdateTrackReleaseAndGroupMBIDByPath(ctx context.Context, path, releaseMBID, releaseGroupMBID string) error {
	if r.db == nil {
		return nil
	}
	relArg := nullableUUIDVal(releaseMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET release_mbid = COALESCE($1::uuid, release_mbid),
		    updated_at = NOW()
		WHERE path = $2`, relArg, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackReleaseAndGroupMBIDByPath: %w", err)
	}
	if rgNorm := domain.NormalizeMBID(releaseGroupMBID); domain.IsValidMBID(rgNorm) {
		if _, err := r.db.ExecContext(ctx, `
			INSERT INTO library_track_meta (path, release_group_mbid, updated_at)
			VALUES ($1, $2, NOW())
			ON CONFLICT (path) DO UPDATE SET
				release_group_mbid = EXCLUDED.release_group_mbid,
				updated_at = NOW()`, path, rgNorm); err != nil {
			return fmt.Errorf("UpdateTrackReleaseAndGroupMBIDByPath meta: %w", err)
		}
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) ClearReleaseMBID(ctx context.Context, releaseMBID string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET release_mbid = NULL, updated_at = NOW()
		WHERE release_mbid = $1::uuid`, domain.NormalizeMBID(releaseMBID))
	if err != nil {
		return fmt.Errorf("ClearReleaseMBID: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) SetTrackCutoffLock(ctx context.Context, id int64, locked bool) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET ignore_cutoff = $2, updated_at = NOW() WHERE id = $1`, id, locked)
	if err != nil {
		return fmt.Errorf("SetTrackCutoffLock: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgTrackRepo) SetTrackStarred(ctx context.Context, id int64, starred bool) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET starred = $2, updated_at = NOW() WHERE id = $1`, id, starred)
	if err != nil {
		return fmt.Errorf("SetTrackStarred: %w", err)
	}
	if r.inTx == nil {
		if _, err := r.db.ExecContext(ctx, `UPDATE library_stats_rollup SET starred_tracks = (SELECT COUNT(*)::int FROM library_tracks WHERE starred = TRUE) WHERE id = 1`); err != nil {
			return fmt.Errorf("SetTrackStarred rollup: %w", err)
		}
	}
	return nil
}

func (r *pgTrackRepo) ReplaceStarredTracks(ctx context.Context, starredIDs []int64) error {
	if r.db == nil {
		return nil
	}
	return r.runTx(ctx, "starred sync tx", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `UPDATE library_tracks SET starred = FALSE WHERE starred = TRUE`); err != nil {
			return fmt.Errorf("clear starred tracks: %w", err)
		}
		if len(starredIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE library_tracks SET starred = TRUE WHERE id = ANY($1)`, pq.Array(starredIDs)); err != nil {
				return fmt.Errorf("set starred tracks: %w", err)
			}
		}
		return nil
	})
}

func (r *pgTrackRepo) UpdateTrackLyrics(ctx context.Context, path, status string, checkedAt time.Time) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET lyric_status = $2, lyric_checked_at = $3, updated_at = NOW()
		WHERE path = $1`, path, status, checkedAt)
	if err != nil {
		return fmt.Errorf("UpdateTrackLyrics: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) DeleteTrackByID(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "delete track by id", func(tx dbConn) error {
		var p string
		if err := tx.QueryRowContext(ctx, `DELETE FROM library_tracks WHERE id = $1 RETURNING path`, id).Scan(&p); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("DeleteTrackByID: %w", err)
		}
		if p != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = $1`, p); err != nil {
				return fmt.Errorf("DeleteTrackByID meta: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = $1`, p); err != nil {
				return fmt.Errorf("DeleteTrackByID loudness: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta WHERE path = $1`, p); err != nil {
				return fmt.Errorf("DeleteTrackByID lyrics: %w", err)
			}
		}
		if r.inTx != nil && r.pendingSummaryRefresh != nil {
			r.pendingSummaryRefresh.Store(true)
		}
		return nil
	}); err != nil {
		return err
	}
	r.bumpSeq()
	if r.inTx == nil {
		r.scheduleSummaryRefresh(ctx)
	}
	return nil
}

func (r *pgTrackRepo) scheduleSummaryRefresh(ctx context.Context) {
	if r.summarySched != nil && r.rawDB != nil {
		bgRepo := &pgTrackRepo{db: r.rawDB, rawDB: r.rawDB, librarySeq: r.librarySeq}
		baseCtx := context.WithoutCancel(ctx)
		r.summarySched.schedule(func() {
			bgCtx, cancel := context.WithTimeout(baseCtx, defaultSummaryRefreshTimeout)
			defer cancel()
			if err := bgRepo.RefreshLibrarySummaries(bgCtx); err != nil {
				log.Printf("WARN background library summary refresh failed: %v", err)
			}
		})
		return
	}
	if err := r.RefreshLibrarySummaries(ctx); err != nil {
		log.Printf("WARN library summary refresh failed: %v", err)
	}
}

func (r *pgTrackRepo) DeleteTrackByPath(ctx context.Context, path string) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "delete track by path", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath loudness: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath lyrics: %w", err)
		}
		if r.inTx != nil && r.pendingSummaryRefresh != nil {
			r.pendingSummaryRefresh.Store(true)
		}
		return nil
	}); err != nil {
		return err
	}
	r.bumpSeq()
	if r.inTx == nil {
		r.scheduleSummaryRefresh(ctx)
	}
	return nil
}

func (r *pgTrackRepo) DeleteTracksByPaths(ctx context.Context, paths []string) error {
	if r.db == nil || len(paths) == 0 {
		return nil
	}
	if err := r.runTx(ctx, "delete tracks by paths", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths loudness: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths lyrics: %w", err)
		}
		if r.inTx != nil && r.pendingSummaryRefresh != nil {
			r.pendingSummaryRefresh.Store(true)
		}
		return nil
	}); err != nil {
		return err
	}
	r.bumpSeq()
	if r.inTx == nil {
		r.scheduleSummaryRefresh(ctx)
	}
	return nil
}

func (r *pgTrackRepo) DeleteTracksByReleaseMBID(ctx context.Context, releaseMBID string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	norm := domain.NormalizeMBID(releaseMBID)
	if err := r.runTx(ctx, "delete tracks by release", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM library_track_meta
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTracksByReleaseMBID meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM loudness_cache
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTracksByReleaseMBID loudness: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM track_lyrics_meta
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTracksByReleaseMBID lyrics: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE release_mbid = $1::uuid`, norm); err != nil {
			return fmt.Errorf("DeleteTracksByReleaseMBID: %w", err)
		}
		if r.inTx != nil && r.pendingSummaryRefresh != nil {
			r.pendingSummaryRefresh.Store(true)
		}
		return nil
	}); err != nil {
		return err
	}
	r.bumpSeq()
	if r.inTx == nil {
		r.scheduleSummaryRefresh(ctx)
	}
	return nil
}

func (r *pgTrackRepo) UpsertTrackMeta(ctx context.Context, meta TrackMetaRow) error {
	if r.db == nil || strings.TrimSpace(meta.Path) == "" {
		return nil
	}
	ctime := meta.Ctime
	if ctime.IsZero() {
		ctime = time.Now().UTC()
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (
			path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes,
			genres, release_group_mbid, release_track_mbid, album_artist, year, ctime, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, NOW())
		ON CONFLICT (path) DO UPDATE SET
			format = COALESCE(NULLIF(EXCLUDED.format, ''), library_track_meta.format),
			bitrate_kbps = CASE WHEN EXCLUDED.bitrate_kbps > 0 THEN EXCLUDED.bitrate_kbps ELSE library_track_meta.bitrate_kbps END,
			bit_depth = CASE WHEN EXCLUDED.bit_depth > 0 THEN EXCLUDED.bit_depth ELSE library_track_meta.bit_depth END,
			sample_rate = CASE WHEN EXCLUDED.sample_rate > 0 THEN EXCLUDED.sample_rate ELSE library_track_meta.sample_rate END,
			size_bytes = CASE WHEN EXCLUDED.size_bytes > 0 THEN EXCLUDED.size_bytes ELSE library_track_meta.size_bytes END,
			genres = CASE WHEN EXCLUDED.genres <> '' THEN EXCLUDED.genres ELSE library_track_meta.genres END,
			release_group_mbid = COALESCE(NULLIF(EXCLUDED.release_group_mbid, ''), library_track_meta.release_group_mbid),
			release_track_mbid = COALESCE(NULLIF(EXCLUDED.release_track_mbid, ''), library_track_meta.release_track_mbid),
			album_artist = COALESCE(NULLIF(EXCLUDED.album_artist, ''), library_track_meta.album_artist),
			year = CASE WHEN EXCLUDED.year > 0 THEN EXCLUDED.year ELSE library_track_meta.year END,
			ctime = EXCLUDED.ctime,
			updated_at = NOW()`,
		meta.Path, meta.Format, meta.BitrateKbps, meta.BitDepth, meta.SampleRate, meta.SizeBytes,
		meta.Genres, meta.ReleaseGroupMBID, meta.ReleaseTrackMBID, meta.AlbumArtist, meta.Year, ctime)
	if err != nil {
		return fmt.Errorf("UpsertTrackMeta: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackMetaPath(ctx context.Context, oldPath, newPath string) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "update track meta path", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `UPDATE library_track_meta SET path = $2, updated_at = NOW() WHERE path = $1`, oldPath, newPath); err != nil {
			return fmt.Errorf("UpdateTrackMetaPath: %w", err)
		}
		return r.updateSidecarPathsTx(ctx, tx, oldPath, newPath)
	}); err != nil {
		return err
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) DeleteTrackMetaByPaths(ctx context.Context, paths []string) error {
	if r.db == nil || len(paths) == 0 {
		return nil
	}
	arr := pq.Array(paths)
	if err := r.runTx(ctx, "delete track meta by paths", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = ANY($1)`, arr); err != nil {
			return fmt.Errorf("DeleteTrackMetaByPaths loudness: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta WHERE path = ANY($1)`, arr); err != nil {
			return fmt.Errorf("DeleteTrackMetaByPaths lyrics: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = ANY($1)`, arr); err != nil {
			return fmt.Errorf("DeleteTrackMetaByPaths: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) DeleteTrackMetaByReleaseMBID(ctx context.Context, releaseMBID string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	norm := domain.NormalizeMBID(releaseMBID)
	if err := r.runTx(ctx, "delete track meta by release", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM loudness_cache
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTrackMetaByReleaseMBID loudness: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM track_lyrics_meta
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTrackMetaByReleaseMBID lyrics: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM library_track_meta
			WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`, norm); err != nil {
			return fmt.Errorf("DeleteTrackMetaByReleaseMBID: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) PutLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64, gainDB, peak string) error {
	if r.db == nil || strings.TrimSpace(path) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO loudness_cache (path, size_bytes, mtime_ns, gain_db, peak, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (path) DO UPDATE SET
			size_bytes = EXCLUDED.size_bytes,
			mtime_ns = EXCLUDED.mtime_ns,
			gain_db = EXCLUDED.gain_db,
			peak = EXCLUDED.peak,
			updated_at = NOW()`,
		path, sizeBytes, mtimeNs, gainDB, peak)
	if err != nil {
		return fmt.Errorf("PutLoudnessCache: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackAlbumTitleByPath(ctx context.Context, path, albumTitle string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET album_title = $1,
		    search_norm = LOWER(TRIM(COALESCE(artist_credit, '') || ' ' || $1 || ' ' || COALESCE(track_title, ''))),
		    updated_at = NOW()
		WHERE path = $2`, albumTitle, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackAlbumTitleByPath: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackDiscNumberByPath(ctx context.Context, path string, discNumber int) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET disc_number = $1, updated_at = NOW() WHERE path = $2`, discNumber, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackDiscNumberByPath: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpsertTrackAlbumArtist(ctx context.Context, path, albumArtist string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, album_artist, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (path) DO UPDATE SET album_artist = EXCLUDED.album_artist, updated_at = NOW()`, path, albumArtist)
	if err != nil {
		return fmt.Errorf("UpsertTrackAlbumArtist: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpsertTrackArtistMBIDs(ctx context.Context, path, artistMBID, albumArtistMBID string) error {
	if r.db == nil {
		return nil
	}
	aMBID := domain.NormalizeMBID(artistMBID)
	aaMBID := domain.NormalizeMBID(albumArtistMBID)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, artist_mbid, album_artist_mbid, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (path) DO UPDATE SET
			artist_mbid       = CASE WHEN EXCLUDED.artist_mbid <> '' THEN EXCLUDED.artist_mbid ELSE library_track_meta.artist_mbid END,
			album_artist_mbid = CASE WHEN EXCLUDED.album_artist_mbid <> '' THEN EXCLUDED.album_artist_mbid ELSE library_track_meta.album_artist_mbid END,
			updated_at        = NOW()`,
		path, aMBID, aaMBID)
	if err != nil {
		return fmt.Errorf("UpsertTrackArtistMBIDs: %w", err)
	}
	r.bumpSeq()
	return nil
}

// FillMissingTrackArtistMBIDs sets artist_mbid / album_artist_mbid only when empty/missing.
func (r *pgTrackRepo) FillMissingTrackArtistMBIDs(ctx context.Context, path, artistMBID, albumArtistMBID string) error {
	if r.db == nil {
		return nil
	}
	aMBID := domain.NormalizeMBID(artistMBID)
	aaMBID := domain.NormalizeMBID(albumArtistMBID)
	if aMBID == "" && aaMBID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, artist_mbid, album_artist_mbid, updated_at)
		VALUES ($1, $2, $3, NOW())
		ON CONFLICT (path) DO UPDATE SET
			artist_mbid       = COALESCE(NULLIF(library_track_meta.artist_mbid, ''), NULLIF(EXCLUDED.artist_mbid, ''), ''),
			album_artist_mbid = COALESCE(NULLIF(library_track_meta.album_artist_mbid, ''), NULLIF(EXCLUDED.album_artist_mbid, ''), ''),
			updated_at        = NOW()`,
		path, aMBID, aaMBID)
	if err != nil {
		return fmt.Errorf("FillMissingTrackArtistMBIDs: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgTrackRepo) GetArtistMBIDForTrackPaths(ctx context.Context, paths []string) (string, error) {
	if r.db == nil || len(paths) == 0 {
		return "", nil
	}
	var mbid string
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(album_artist_mbid, ''), artist_mbid)
		FROM library_track_meta
		WHERE path = ANY($1)
		  AND (album_artist_mbid <> '' OR artist_mbid <> '')
		LIMIT 1`, pq.Array(paths)).Scan(&mbid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("GetArtistMBIDForTrackPaths: %w", err)
	}
	return domain.NormalizeMBID(mbid), nil
}

func (r *pgTrackRepo) UpsertTrackMetaBatchEdit(ctx context.Context, path, albumArtist, genres string, year int) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, album_artist, genres, year, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (path) DO UPDATE SET
			album_artist = COALESCE(NULLIF(EXCLUDED.album_artist, ''), library_track_meta.album_artist),
			genres = COALESCE(NULLIF(EXCLUDED.genres, ''), library_track_meta.genres),
			year = CASE WHEN EXCLUDED.year > 0 THEN EXCLUDED.year ELSE library_track_meta.year END,
			updated_at = NOW()`, path, strings.TrimSpace(albumArtist), strings.TrimSpace(genres), year)
	if err != nil {
		return fmt.Errorf("UpsertTrackMetaBatchEdit: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpsertTrackMetaAudio(ctx context.Context, path string, bps, depth, sr int) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, bitrate_kbps, bit_depth, sample_rate, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (path) DO UPDATE SET
			bitrate_kbps = EXCLUDED.bitrate_kbps,
			bit_depth = EXCLUDED.bit_depth,
			sample_rate = EXCLUDED.sample_rate,
			updated_at = NOW()`, path, bps, depth, sr)
	if err != nil {
		return fmt.Errorf("UpsertTrackMetaAudio: %w", err)
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpsertTrackReleaseTrackMBID(ctx context.Context, path, releaseTrackMBID string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, release_track_mbid, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (path) DO UPDATE SET release_track_mbid = EXCLUDED.release_track_mbid, updated_at = NOW()`,
		path, domain.NormalizeMBID(releaseTrackMBID))
	if err != nil {
		return fmt.Errorf("UpsertTrackReleaseTrackMBID: %w", err)
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpdateTrackBatchEdit(ctx context.Context, id int64, title, artist, album, releaseMBID string) error {
	if r.db == nil {
		return nil
	}
	var sets []string
	var args []any
	add := func(col string, val any) string {
		args = append(args, val)
		ph := fmt.Sprintf("$%d", len(args))
		sets = append(sets, col+" = "+ph)
		return ph
	}
	titleExpr, artistExpr, albumExpr := "COALESCE(track_title, '')", "COALESCE(artist_credit, '')", "COALESCE(album_title, '')"
	if title != "" {
		titleExpr = add("track_title", title)
	}
	if artist != "" {
		artistExpr = add("artist_credit", artist)
	}
	if album != "" {
		albumExpr = add("album_title", album)
	}
	if domain.IsValidMBID(releaseMBID) {
		args = append(args, domain.NormalizeMBID(releaseMBID))
		sets = append(sets, fmt.Sprintf("release_mbid = $%d::uuid", len(args)))
	}
	if len(sets) == 0 {
		return nil
	}
	if title != "" || artist != "" || album != "" {
		sets = append(sets, fmt.Sprintf("search_norm = LOWER(TRIM(%s || ' ' || %s || ' ' || %s))", artistExpr, albumExpr, titleExpr))
	}
	sets = append(sets, "updated_at = NOW()")
	args = append(args, id)
	q := fmt.Sprintf("UPDATE library_tracks SET %s WHERE id = $%d", strings.Join(sets, ", "), len(args))
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("UpdateTrackBatchEdit track %d: %w", id, err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) ClearTrackReleaseMBID(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET release_mbid = NULL, updated_at = NOW() WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("ClearTrackReleaseMBID: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) ToggleTrackCutoffLock(ctx context.Context, id int64) (bool, error) {
	if r.db == nil {
		return false, fmt.Errorf("database unavailable")
	}
	var locked bool
	err := r.db.QueryRowContext(ctx, `
		UPDATE library_tracks
		SET ignore_cutoff = NOT COALESCE(ignore_cutoff, FALSE), updated_at = NOW()
		WHERE id = $1
		RETURNING ignore_cutoff`, id).Scan(&locked)
	if err != nil {
		return false, fmt.Errorf("toggle cutoff lock: %w", err)
	}
	r.bumpSeq()
	return locked, nil
}

func (r *pgTrackRepo) ToggleTrackIgnoreMBMatching(ctx context.Context, id int64) (bool, error) {
	if r.db == nil {
		return false, fmt.Errorf("database unavailable")
	}
	var ignored bool
	err := r.db.QueryRowContext(ctx, `
		UPDATE library_tracks
		SET ignore_mb_matching = NOT COALESCE(ignore_mb_matching, FALSE), updated_at = NOW()
		WHERE id = $1
		RETURNING ignore_mb_matching`, id).Scan(&ignored)
	if err != nil {
		return false, fmt.Errorf("toggle ignore mb matching: %w", err)
	}
	r.bumpSeq()
	return ignored, nil
}

func (r *pgTrackRepo) SetTracksIgnoreMBMatching(ctx context.Context, ids []int64, ignore bool) error {
	if r.db == nil || len(ids) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET ignore_mb_matching = $2, updated_at = NOW()
		WHERE id = ANY($1)`, pq.Array(ids), ignore)
	if err != nil {
		return fmt.Errorf("set tracks ignore mb matching: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgTrackRepo) UpdateTrackReplaced(ctx context.Context, id int64, newPath string, durationMS int) error {
	if r.db == nil {
		return nil
	}
	if err := r.runTx(ctx, "update track replaced tx", func(tx dbConn) error {
		var oldPath string
		_ = tx.QueryRowContext(ctx, `SELECT path FROM library_tracks WHERE id = $1`, id).Scan(&oldPath)
		if _, err := tx.ExecContext(ctx, `
			UPDATE library_tracks
			SET path = $1, duration_ms = COALESCE(NULLIF($2, 0), duration_ms), updated_at = NOW()
			WHERE id = $3`, newPath, durationMS, id); err != nil {
			return fmt.Errorf("UpdateTrackReplaced: %w", err)
		}
		return r.updateSidecarPathsTx(ctx, tx, oldPath, newPath)
	}); err != nil {
		return err
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) ReassignTrackByID(ctx context.Context, id int64, disc, track int, title, recMBID string) error {
	if r.db == nil {
		return nil
	}
	recArg := nullableUUIDVal(recMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET disc_number = $1,
		    track_number = $2,
		    track_title = COALESCE(NULLIF($3, ''), track_title),
		    recording_mbid = COALESCE($4::uuid, recording_mbid),
		    search_norm = LOWER(TRIM(COALESCE(artist_credit, '') || ' ' || COALESCE(album_title, '') || ' ' || COALESCE(NULLIF($3, ''), track_title))),
		    updated_at = NOW()
		WHERE id = $5`, disc, track, title, recArg, id)
	if err != nil {
		return fmt.Errorf("ReassignTrackByID: %w", err)
	}
	return r.refreshSummariesIfStandalone(ctx)
}

func (r *pgTrackRepo) UpsertReassignedTrack(ctx context.Context, path, releaseMBID, recMBID, title string, disc, track int) error {
	if r.db == nil {
		return nil
	}
	recArg := nullableUUIDVal(recMBID)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO library_tracks (path, read_only, release_mbid, recording_mbid, track_title, disc_number, track_number)
		VALUES ($1, FALSE, NULLIF($2, '')::uuid, $3::uuid, NULLIF($4, ''), $5, $6)
		ON CONFLICT (path) DO UPDATE SET
			release_mbid = COALESCE(EXCLUDED.release_mbid, library_tracks.release_mbid),
			recording_mbid = COALESCE(EXCLUDED.recording_mbid, library_tracks.recording_mbid),
			track_title = COALESCE(EXCLUDED.track_title, library_tracks.track_title),
			disc_number = EXCLUDED.disc_number,
			track_number = EXCLUDED.track_number,
			updated_at = NOW()`, path, releaseMBID, recArg, title, disc, track)
	if err != nil {
		return fmt.Errorf("UpsertReassignedTrack: %w", err)
	}
	r.bumpSeq()
	return r.refreshSummariesIfStandalone(ctx)
}

const scanPersistBatchSize = 500

func (r *pgTrackRepo) PersistScannedTracks(ctx context.Context, tracks []ScannedTrackInput) error {
	if r.db == nil || len(tracks) == 0 {
		return nil
	}
	for start := 0; start < len(tracks); start += scanPersistBatchSize {
		end := min(start+scanPersistBatchSize, len(tracks))
		chunk := tracks[start:end]
		if err := r.runTx(ctx, "library_tracks upsert", func(tx dbConn) error {
			if err := ensureStubReleasesForChunk(ctx, tx, chunk); err != nil {
				return err
			}
			return upsertTrackBatch(ctx, tx, chunk)
		}); err != nil {
			return err
		}
		r.bumpSeq()
	}
	return nil
}

func ensureStubReleasesForChunk(ctx context.Context, tx dbConn, chunk []ScannedTrackInput) error {
	type rgStub struct {
		mbid  string
		title string
	}
	type relStub struct {
		mbid         string
		rgMBID       string
		title        string
		artistCredit string
	}
	seenRGs := make(map[string]int)
	var rgs []rgStub
	seenRels := make(map[string]int)
	var rels []relStub

	for _, tr := range chunk {
		relMBID := domain.NormalizeMBID(tr.ReleaseMBID)
		if !domain.IsValidMBID(relMBID) {
			continue
		}
		rgMBID := domain.NormalizeMBID(tr.ReleaseGroupMBID)
		if !domain.IsValidMBID(rgMBID) || rgMBID == relMBID {
			rgMBID = ""
		}
		albumTitle := domain.FirstNonEmpty(tr.AlbumTitle, "Unknown Album")
		artistCredit := domain.FirstNonEmpty(tr.ArtistCredit, tr.AlbumArtist, "Unknown Artist")
		if rgMBID != "" {
			if _, ok := seenRGs[rgMBID]; !ok {
				seenRGs[rgMBID] = len(rgs)
				rgs = append(rgs, rgStub{mbid: rgMBID, title: albumTitle})
			}
		}
		if idx, ok := seenRels[relMBID]; !ok {
			seenRels[relMBID] = len(rels)
			rels = append(rels, relStub{
				mbid:         relMBID,
				rgMBID:       rgMBID,
				title:        albumTitle,
				artistCredit: artistCredit,
			})
		} else if rels[idx].rgMBID == "" && rgMBID != "" {
			rels[idx].rgMBID = rgMBID
		}
	}

	if len(rgs) > 0 {
		rgMBIDs := make([]string, len(rgs))
		rgTitles := make([]string, len(rgs))
		for i, rg := range rgs {
			rgMBIDs[i] = rg.mbid
			rgTitles[i] = rg.title
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO release_groups (mbid, title, monitored)
			SELECT u.mbid, u.title, FALSE
			FROM UNNEST($1::uuid[], $2::text[]) AS u(mbid, title)
			ON CONFLICT (mbid) DO NOTHING`,
			pq.Array(rgMBIDs), pq.Array(rgTitles)); err != nil {
			return fmt.Errorf("ensure release_groups batch (%d): %w", len(rgs), err)
		}
	}

	if len(rels) > 0 {
		relMBIDs := make([]string, len(rels))
		relRGMBIDs := make([]sql.NullString, len(rels))
		relTitles := make([]string, len(rels))
		relArtists := make([]string, len(rels))
		for i, rel := range rels {
			relMBIDs[i] = rel.mbid
			if domain.IsValidMBID(rel.rgMBID) {
				relRGMBIDs[i] = sql.NullString{String: domain.NormalizeMBID(rel.rgMBID), Valid: true}
			}
			relTitles[i] = rel.title
			relArtists[i] = rel.artistCredit
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO releases (mbid, release_group_mbid, title, artist_credit)
			SELECT u.mbid, u.rg_mbid, u.title, u.artist_credit
			FROM UNNEST($1::uuid[], $2::uuid[], $3::text[], $4::text[]) AS u(mbid, rg_mbid, title, artist_credit)
			ON CONFLICT (mbid) DO UPDATE SET
				release_group_mbid = COALESCE(EXCLUDED.release_group_mbid, NULLIF(releases.release_group_mbid, releases.mbid))`,
			pq.Array(relMBIDs), pq.Array(relRGMBIDs), pq.Array(relTitles), pq.Array(relArtists)); err != nil {
			return fmt.Errorf("ensure releases batch (%d): %w", len(rels), err)
		}
	}
	return nil
}

func nullableUUIDNullString(raw string) sql.NullString {
	norm := domain.NormalizeMBID(raw)
	if !domain.IsValidMBID(norm) {
		return sql.NullString{}
	}
	return sql.NullString{String: norm, Valid: true}
}

func upsertTrackBatch(ctx context.Context, tx dbConn, batch []ScannedTrackInput) error {
	n := len(batch)
	paths := make([]string, n)
	relMBIDs := make([]sql.NullString, n)
	recMBIDs := make([]sql.NullString, n)
	artists := make([]string, n)
	albums := make([]string, n)
	titles := make([]string, n)
	discs := make([]int32, n)
	trackNums := make([]int32, n)
	durations := make([]sql.NullInt32, n)
	readOnlies := make([]bool, n)
	searchNorms := make([]string, n)

	for i, tr := range batch {
		path := stripNUL(tr.Path)
		artist := stripNUL(tr.ArtistCredit)
		albumArtist := stripNUL(tr.AlbumArtist)
		album := stripNUL(tr.AlbumTitle)
		title := stripNUL(tr.TrackTitle)
		paths[i] = path
		relMBIDs[i] = nullableUUIDNullString(stripNUL(tr.ReleaseMBID))
		recMBIDs[i] = nullableUUIDNullString(stripNUL(tr.RecordingMBID))
		artists[i] = artist
		albums[i] = album
		titles[i] = title
		discs[i] = int32(tr.DiscNumber)
		trackNums[i] = int32(tr.TrackNumber)
		if tr.DurationMS > 0 {
			durations[i] = sql.NullInt32{Int32: int32(tr.DurationMS), Valid: true}
		}
		readOnlies[i] = tr.ReadOnly
		searchNorms[i] = stripNUL(domain.FoldSearchText(artist + " " + albumArtist + " " + album + " " + title))
	}

	const q = `
		INSERT INTO library_tracks (
			path, release_mbid, recording_mbid, artist_credit,
			album_title, track_title, disc_number, track_number,
			duration_ms, read_only, search_norm, updated_at
		)
		SELECT u.path, u.release_mbid, u.recording_mbid, u.artist_credit,
		       u.album_title, u.track_title, u.disc_number, u.track_number,
		       u.duration_ms, u.read_only, u.search_norm, NOW()
		FROM UNNEST(
			$1::text[], $2::uuid[], $3::uuid[], $4::text[],
			$5::text[], $6::text[], $7::integer[], $8::integer[],
			$9::integer[], $10::boolean[], $11::text[]
		) AS u(path, release_mbid, recording_mbid, artist_credit, album_title, track_title, disc_number, track_number, duration_ms, read_only, search_norm)
		ON CONFLICT (path) DO UPDATE SET
			release_mbid   = EXCLUDED.release_mbid,
			recording_mbid = EXCLUDED.recording_mbid,
			artist_credit  = EXCLUDED.artist_credit,
			album_title    = EXCLUDED.album_title,
			track_title    = EXCLUDED.track_title,
			disc_number    = EXCLUDED.disc_number,
			track_number   = EXCLUDED.track_number,
			duration_ms    = EXCLUDED.duration_ms,
			read_only      = EXCLUDED.read_only,
			search_norm    = EXCLUDED.search_norm,
			updated_at     = NOW()`

	if _, err := tx.ExecContext(ctx, q,
		pq.Array(paths), pq.Array(relMBIDs), pq.Array(recMBIDs), pq.Array(artists),
		pq.Array(albums), pq.Array(titles), pq.Array(discs), pq.Array(trackNums),
		pq.Array(durations), pq.Array(readOnlies), pq.Array(searchNorms),
	); err != nil {
		return fmt.Errorf("upsert library_tracks batch (%d): %w", len(batch), err)
	}
	return nil
}

func (r *pgTrackRepo) PersistScannedTrackMeta(ctx context.Context, tracks []ScannedTrackInput) error {
	if r.db == nil || len(tracks) == 0 {
		return nil
	}
	for start := 0; start < len(tracks); start += scanPersistBatchSize {
		end := min(start+scanPersistBatchSize, len(tracks))
		if err := upsertTrackMetaBatch(ctx, r.db, tracks[start:end]); err != nil {
			return err
		}
	}
	r.bumpSeq()
	return nil
}

func stripNUL(s string) string {
	return strings.ReplaceAll(s, "\x00", "")
}

func upsertTrackMetaBatch(ctx context.Context, db dbConn, batch []ScannedTrackInput) error {
	n := len(batch)
	paths := make([]string, n)
	formats := make([]string, n)
	bitrates := make([]int32, n)
	bitDepths := make([]int32, n)
	sampleRates := make([]int32, n)
	sizeBytes := make([]int64, n)
	genres := make([]string, n)
	rgMBIDs := make([]string, n)
	rtMBIDs := make([]string, n)
	albumArtists := make([]string, n)
	years := make([]int32, n)
	mtimeNs := make([]int64, n)

	for i, tr := range batch {
		paths[i] = stripNUL(tr.Path)
		formats[i] = stripNUL(tr.Format)
		bitrates[i] = int32(tr.BitrateKbps)
		bitDepths[i] = int32(tr.BitDepth)
		sampleRates[i] = int32(tr.SampleRate)
		sizeBytes[i] = tr.SizeBytes
		genres[i] = stripNUL(tr.Genres)
		rgMBIDs[i] = stripNUL(tr.ReleaseGroupMBID)
		rtMBIDs[i] = stripNUL(tr.ReleaseTrackMBID)
		albumArtists[i] = stripNUL(strings.TrimSpace(tr.AlbumArtist))
		years[i] = int32(tr.Year)
		mtimeNs[i] = tr.MtimeNs
	}

	const q = `
		INSERT INTO library_track_meta (
			path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes,
			genres, release_group_mbid, release_track_mbid, album_artist, year, mtime_ns, updated_at
		)
		SELECT u.path, u.format, u.bitrate_kbps, u.bit_depth, u.sample_rate, u.size_bytes,
		       u.genres, u.release_group_mbid, u.release_track_mbid, u.album_artist, u.year, u.mtime_ns, NOW()
		FROM UNNEST(
			$1::text[], $2::text[], $3::integer[], $4::integer[], $5::integer[], $6::bigint[],
			$7::text[], $8::text[], $9::text[], $10::text[], $11::integer[], $12::bigint[]
		) AS u(path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes, genres, release_group_mbid, release_track_mbid, album_artist, year, mtime_ns)
		ON CONFLICT (path) DO UPDATE SET
			format             = EXCLUDED.format,
			bitrate_kbps       = EXCLUDED.bitrate_kbps,
			bit_depth          = EXCLUDED.bit_depth,
			sample_rate        = EXCLUDED.sample_rate,
			size_bytes         = CASE WHEN EXCLUDED.size_bytes > 0 THEN EXCLUDED.size_bytes ELSE library_track_meta.size_bytes END,
			genres             = COALESCE(NULLIF(EXCLUDED.genres, ''), library_track_meta.genres),
			release_group_mbid = COALESCE(NULLIF(EXCLUDED.release_group_mbid, ''), library_track_meta.release_group_mbid),
			release_track_mbid = COALESCE(NULLIF(EXCLUDED.release_track_mbid, ''), library_track_meta.release_track_mbid),
			album_artist       = COALESCE(NULLIF(EXCLUDED.album_artist, ''), library_track_meta.album_artist),
			year               = CASE WHEN EXCLUDED.year > 0 THEN EXCLUDED.year ELSE library_track_meta.year END,
			mtime_ns           = CASE WHEN EXCLUDED.mtime_ns > 0 THEN EXCLUDED.mtime_ns ELSE library_track_meta.mtime_ns END,
			updated_at         = NOW()`

	if _, err := db.ExecContext(ctx, q,
		pq.Array(paths), pq.Array(formats), pq.Array(bitrates), pq.Array(bitDepths), pq.Array(sampleRates), pq.Array(sizeBytes),
		pq.Array(genres), pq.Array(rgMBIDs), pq.Array(rtMBIDs), pq.Array(albumArtists), pq.Array(years), pq.Array(mtimeNs),
	); err != nil {
		return fmt.Errorf("upsert library_track_meta batch (%d): %w", len(batch), err)
	}
	return nil
}

func populateTempKeepPaths(ctx context.Context, tx dbConn, paths []string) error {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE _keep_paths (path TEXT PRIMARY KEY) ON COMMIT DROP`); err != nil {
		return fmt.Errorf("create temp _keep_paths: %w", err)
	}
	seen := make(map[string]struct{}, len(paths))
	if sqlTx, ok := tx.(*sql.Tx); ok {
		stmt, err := sqlTx.PrepareContext(ctx, `COPY "_keep_paths" ("path") FROM STDIN`)
		if err != nil {
			return fmt.Errorf("prepare copy _keep_paths: %w", err)
		}
		defer func() { _ = stmt.Close() }()
		for _, p := range paths {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			if _, err := stmt.ExecContext(ctx, p); err != nil {
				return fmt.Errorf("copy _keep_paths: %w", err)
			}
		}
		if _, err := stmt.ExecContext(ctx); err != nil {
			return fmt.Errorf("flush copy _keep_paths: %w", err)
		}
		if err := stmt.Close(); err != nil {
			return fmt.Errorf("close copy _keep_paths: %w", err)
		}
		return nil
	}
	// Fallback for non-*sql.Tx test stubs.
	dedup := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			dedup = append(dedup, p)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO _keep_paths (path) SELECT UNNEST($1::text[]) ON CONFLICT DO NOTHING`, pq.Array(dedup))
	return err
}

func (r *pgTrackRepo) PruneMissingTracks(ctx context.Context, paths []string) (int64, error) {
	if r.db == nil || len(paths) == 0 {
		return 0, nil
	}
	var n int64
	if err := r.runTx(ctx, "prune missing tracks tx", func(tx dbConn) error {
		if err := populateTempKeepPaths(ctx, tx, paths); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM library_tracks lt WHERE NOT EXISTS (SELECT 1 FROM _keep_paths kp WHERE kp.path = lt.path)`)
		if err != nil {
			return fmt.Errorf("prune missing library_tracks: %w", err)
		}
		n, _ = res.RowsAffected()
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta m WHERE NOT EXISTS (SELECT 1 FROM _keep_paths kp WHERE kp.path = m.path)`); err != nil {
			return fmt.Errorf("prune missing library_track_meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache lc WHERE NOT EXISTS (SELECT 1 FROM _keep_paths kp WHERE kp.path = lc.path)`); err != nil {
			return fmt.Errorf("prune missing loudness_cache: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta tlm WHERE NOT EXISTS (SELECT 1 FROM _keep_paths kp WHERE kp.path = tlm.path)`); err != nil {
			return fmt.Errorf("prune missing track_lyrics_meta: %w", err)
		}
		return nil
	}); err != nil {
		return n, err
	}
	r.bumpSeq()
	if n > 0 {
		if refErr := r.refreshSummariesIfStandalone(ctx); refErr != nil {
			return n, refErr
		}
	}
	return n, nil
}

func (r *pgTrackRepo) PruneMissingTracksForRoot(ctx context.Context, root string, rootPaths []string) (int64, error) {
	return r.PruneMissingTracksForRootExcluding(ctx, root, rootPaths, nil)
}

func (r *pgTrackRepo) PruneMissingTracksForRootExcluding(ctx context.Context, root string, rootPaths []string, excludePrefixes []string) (int64, error) {
	if r.db == nil || len(rootPaths) == 0 {
		return 0, nil
	}
	escaper := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	prefix := root + "/"
	escapedPrefix := escaper.Replace(prefix) + "%"

	var exExact, exPats []string
	for _, raw := range excludePrefixes {
		clean := strings.TrimRight(strings.TrimSpace(raw), "/")
		if clean == "" {
			continue
		}
		exExact = append(exExact, clean)
		exPats = append(exPats, escaper.Replace(clean+"/")+"%")
	}

	var n int64
	if err := r.runTx(ctx, "prune missing tracks for root tx", func(tx dbConn) error {
		if err := populateTempKeepPaths(ctx, tx, rootPaths); err != nil {
			return err
		}
		excludeClause := ""
		args := []any{root, escapedPrefix}
		if len(exExact) > 0 {
			excludeClause = `
			  AND NOT EXISTS (
				SELECT 1 FROM unnest($3::text[], $4::text[]) AS sp(exact, pat)
				WHERE %s = sp.exact OR %s LIKE sp.pat ESCAPE '\'
			  )`
			args = append(args, pq.Array(exExact), pq.Array(exPats))
		}
		execPrune := func(table, alias string) (int64, error) {
			extra := ""
			if excludeClause != "" {
				extra = fmt.Sprintf(excludeClause, alias+".path", alias+".path")
			}
			q := fmt.Sprintf(`
				DELETE FROM %s %s
				WHERE (%s.path = $1 OR %s.path LIKE $2 ESCAPE '\')
				  AND NOT EXISTS (SELECT 1 FROM _keep_paths kp WHERE kp.path = %s.path)%s`,
				table, alias, alias, alias, alias, extra)
			res, err := tx.ExecContext(ctx, q, args...)
			if err != nil {
				return 0, fmt.Errorf("prune missing %s for %s: %w", table, root, err)
			}
			affected, _ := res.RowsAffected()
			return affected, nil
		}
		var err error
		if n, err = execPrune("library_tracks", "lt"); err != nil {
			return err
		}
		for _, t := range [][2]string{
			{"library_track_meta", "m"},
			{"loudness_cache", "lc"},
			{"track_lyrics_meta", "tlm"},
		} {
			if _, err := execPrune(t[0], t[1]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return n, err
	}
	r.bumpSeq()
	if n > 0 {
		if refErr := r.refreshSummariesIfStandalone(ctx); refErr != nil {
			return n, refErr
		}
	}
	return n, nil
}

// PruneTracksOutsideRoots deletes indexed tracks whose path is not under any configured root.
// An empty or "/" root list is a no-op so transient misconfiguration never wipes the library.
func (r *pgTrackRepo) PruneTracksOutsideRoots(ctx context.Context, roots []string) (int64, error) {
	if r.db == nil || len(roots) == 0 {
		return 0, nil
	}
	var conds []string
	var args []any
	escaper := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	for _, raw := range roots {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean == "" || clean == "." || clean == string(filepath.Separator) {
			return 0, nil
		}
		prefix := clean + "/"
		args = append(args, clean, escaper.Replace(prefix)+"%")
		conds = append(conds, fmt.Sprintf(`NOT (path = $%d OR path LIKE $%d ESCAPE '\')`, len(args)-1, len(args)))
	}
	if len(conds) == 0 {
		return 0, nil
	}
	where := strings.Join(conds, " AND ")
	var n int64
	if err := r.runTx(ctx, "prune tracks outside roots tx", func(tx dbConn) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE `+where, args...)
		if err != nil {
			return fmt.Errorf("prune library_tracks outside roots: %w", err)
		}
		n, _ = res.RowsAffected()
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE `+where, args...); err != nil {
			return fmt.Errorf("prune library_track_meta outside roots: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE `+where, args...); err != nil {
			return fmt.Errorf("prune loudness_cache outside roots: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM track_lyrics_meta WHERE `+where, args...); err != nil {
			return fmt.Errorf("prune track_lyrics_meta outside roots: %w", err)
		}
		return nil
	}); err != nil {
		return n, err
	}
	if n > 0 {
		r.bumpSeq()
		if refErr := r.refreshSummariesIfStandalone(ctx); refErr != nil {
			return n, refErr
		}
	}
	return n, nil
}

func nullableUUIDVal(raw string) sql.NullString {
	n := domain.NormalizeMBID(raw)
	if !domain.IsValidMBID(n) {
		return sql.NullString{}
	}
	return sql.NullString{String: n, Valid: true}
}

func (r *pgTrackRepo) UpdateTrackDuration(ctx context.Context, id int64, durationMS int) error {
	if r.db == nil {
		return fmt.Errorf("store is nil")
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET duration_ms = $2, updated_at = NOW()
		WHERE id = $1`, id, durationMS); err != nil {
		return fmt.Errorf("update track duration %d: %w", id, err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgTrackRepo) UpsertTrackLyricsMeta(ctx context.Context, path, lyricTier, provider string, attemptAt *time.Time) error {
	if r.db == nil {
		return nil
	}
	tier := strings.ToLower(strings.TrimSpace(lyricTier))
	switch tier {
	case "plain", "synced", "enhanced":
	default:
		tier = "none"
	}
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO track_lyrics_meta (path, lyric_tier, provider, last_upgrade_attempt_at, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (path) DO UPDATE SET
			lyric_tier = EXCLUDED.lyric_tier,
			provider = CASE WHEN EXCLUDED.provider <> '' THEN EXCLUDED.provider ELSE track_lyrics_meta.provider END,
			last_upgrade_attempt_at = COALESCE(EXCLUDED.last_upgrade_attempt_at, track_lyrics_meta.last_upgrade_attempt_at),
			updated_at = NOW()`,
		path, tier, strings.TrimSpace(provider), attemptAt,
	); err != nil {
		return fmt.Errorf("upsert track_lyrics_meta %s: %w", path, err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackHealthMeta(ctx context.Context, path string, hasCover *bool, coverCheckedAt *time.Time, probeStatus string, probeCheckedAt *time.Time) error {
	if r.db == nil {
		return nil
	}
	ps := strings.ToLower(strings.TrimSpace(probeStatus))
	switch ps {
	case "", "ok", "corrupt", "unreadable":
	default:
		ps = ""
	}
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO library_track_meta (path, has_cover, cover_checked_at, probe_status, probe_checked_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (path) DO UPDATE SET
			has_cover = COALESCE(EXCLUDED.has_cover, library_track_meta.has_cover),
			cover_checked_at = COALESCE(EXCLUDED.cover_checked_at, library_track_meta.cover_checked_at),
			probe_status = CASE WHEN EXCLUDED.probe_status <> '' THEN EXCLUDED.probe_status ELSE library_track_meta.probe_status END,
			probe_checked_at = COALESCE(EXCLUDED.probe_checked_at, library_track_meta.probe_checked_at),
			updated_at = NOW()`,
		path, hasCover, coverCheckedAt, ps, probeCheckedAt,
	); err != nil {
		return fmt.Errorf("update track health meta %s: %w", path, err)
	}
	return nil
}
