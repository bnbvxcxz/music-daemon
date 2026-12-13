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

func (r *pgTrackRepo) UpdateTrackPath(ctx context.Context, id int64, newPath string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET path = $2, updated_at = NOW() WHERE id = $1`, id, newPath)
	if err != nil {
		return fmt.Errorf("UpdateTrackPath: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackPathByOldPath(ctx context.Context, oldPath, newPath string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET path = $2, updated_at = NOW() WHERE path = $1`, oldPath, newPath)
	if err != nil {
		return fmt.Errorf("UpdateTrackPathByOldPath: %w", err)
	}
	return nil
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
	return nil
}

func (r *pgTrackRepo) UpdateTrackTagsByPath(ctx context.Context, path, title, artist, album string, disc, track int, releaseMBID, recordingMBID string) error {
	if r.db == nil {
		return nil
	}
	relArg := nullableUUIDVal(releaseMBID)
	recArg := nullableUUIDVal(recordingMBID)
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET track_title = $1, artist_credit = $2, album_title = $3,
		    disc_number = $4, track_number = $5,
		    release_mbid = $6::uuid, recording_mbid = $7::uuid, updated_at = NOW()
		WHERE path = $8`,
		title, artist, album, disc, track,
		relArg, recArg, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackTagsByPath: %w", err)
	}
	return nil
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
		    updated_at = NOW()
		WHERE id = $4`,
		title, artist, recArg, trackID, trackNum, discNum)
	if err != nil {
		return fmt.Errorf("UpdateTrackPartialTags: %w", err)
	}
	return nil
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
	return nil
}

func (r *pgTrackRepo) UpdateTrackReleaseMBIDByPath(ctx context.Context, path, releaseMBID string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET release_mbid = $1, updated_at = NOW() WHERE path = $2`, releaseMBID, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackReleaseMBIDByPath: %w", err)
	}
	return nil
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
	return nil
}

func (r *pgTrackRepo) SetTrackCutoffLock(ctx context.Context, id int64, locked bool) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET ignore_cutoff = $2, updated_at = NOW() WHERE id = $1`, id, locked)
	if err != nil {
		return fmt.Errorf("SetTrackCutoffLock: %w", err)
	}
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
	return r.runTx(ctx, "delete track by id", func(tx dbConn) error {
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
		}
		return nil
	})
}

func (r *pgTrackRepo) DeleteTrackByPath(ctx context.Context, path string) error {
	if r.db == nil {
		return nil
	}
	return r.runTx(ctx, "delete track by path", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = $1`, path); err != nil {
			return fmt.Errorf("DeleteTrackByPath loudness: %w", err)
		}
		return nil
	})
}

func (r *pgTrackRepo) DeleteTracksByPaths(ctx context.Context, paths []string) error {
	if r.db == nil || len(paths) == 0 {
		return nil
	}
	return r.runTx(ctx, "delete tracks by paths", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths meta: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM loudness_cache WHERE path = ANY($1)`, pq.Array(paths)); err != nil {
			return fmt.Errorf("DeleteTracksByPaths loudness: %w", err)
		}
		return nil
	})
}

func (r *pgTrackRepo) DeleteTracksByReleaseMBID(ctx context.Context, releaseMBID string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	norm := domain.NormalizeMBID(releaseMBID)
	return r.runTx(ctx, "delete tracks by release", func(tx dbConn) error {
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
		if _, err := tx.ExecContext(ctx, `DELETE FROM library_tracks WHERE release_mbid = $1::uuid`, norm); err != nil {
			return fmt.Errorf("DeleteTracksByReleaseMBID: %w", err)
		}
		return nil
	})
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
	return nil
}

func (r *pgTrackRepo) UpdateTrackMetaPath(ctx context.Context, oldPath, newPath string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_track_meta SET path = $2, updated_at = NOW() WHERE path = $1`, oldPath, newPath)
	if err != nil {
		return fmt.Errorf("UpdateTrackMetaPath: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) DeleteTrackMetaByPaths(ctx context.Context, paths []string) error {
	if r.db == nil || len(paths) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM library_track_meta WHERE path = ANY($1)`, pq.Array(paths))
	if err != nil {
		return fmt.Errorf("DeleteTrackMetaByPaths: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) DeleteTrackMetaByReleaseMBID(ctx context.Context, releaseMBID string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		DELETE FROM library_track_meta
		WHERE path IN (SELECT path FROM library_tracks WHERE release_mbid = $1::uuid)`,
		domain.NormalizeMBID(releaseMBID))
	if err != nil {
		return fmt.Errorf("DeleteTrackMetaByReleaseMBID: %w", err)
	}
	return nil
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
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET album_title = $1, updated_at = NOW() WHERE path = $2`, albumTitle, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackAlbumTitleByPath: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) UpdateTrackDiscNumberByPath(ctx context.Context, path string, discNumber int) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET disc_number = $1, updated_at = NOW() WHERE path = $2`, discNumber, path)
	if err != nil {
		return fmt.Errorf("UpdateTrackDiscNumberByPath: %w", err)
	}
	return nil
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
	return nil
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
	return nil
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
	return nil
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
	return nil
}

func (r *pgTrackRepo) UpdateTrackBatchEdit(ctx context.Context, id int64, title, artist, album, releaseMBID string) error {
	if r.db == nil {
		return nil
	}
	if title != "" {
		if _, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET track_title = $1, updated_at = NOW() WHERE id = $2`, title, id); err != nil {
			return fmt.Errorf("update track_title for track %d: %w", id, err)
		}
	}
	if artist != "" {
		if _, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET artist_credit = $1, updated_at = NOW() WHERE id = $2`, artist, id); err != nil {
			return fmt.Errorf("update artist_credit for track %d: %w", id, err)
		}
	}
	if album != "" {
		if _, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET album_title = $1, updated_at = NOW() WHERE id = $2`, album, id); err != nil {
			return fmt.Errorf("update album_title for track %d: %w", id, err)
		}
	}
	if domain.IsValidMBID(releaseMBID) {
		if _, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET release_mbid = $1::uuid, updated_at = NOW() WHERE id = $2`, domain.NormalizeMBID(releaseMBID), id); err != nil {
			return fmt.Errorf("update release_mbid for track %d: %w", id, err)
		}
	}
	return nil
}

func (r *pgTrackRepo) ClearTrackReleaseMBID(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE library_tracks SET release_mbid = NULL, updated_at = NOW() WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("ClearTrackReleaseMBID: %w", err)
	}
	return nil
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
	return nil
}

func (r *pgTrackRepo) UpdateTrackReplaced(ctx context.Context, id int64, newPath string, durationMS int) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_tracks
		SET path = $1, duration_ms = COALESCE(NULLIF($2, 0), duration_ms), updated_at = NOW()
		WHERE id = $3`, newPath, durationMS, id)
	if err != nil {
		return fmt.Errorf("UpdateTrackReplaced: %w", err)
	}
	return nil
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
		    updated_at = NOW()
		WHERE id = $5`, disc, track, title, recArg, id)
	if err != nil {
		return fmt.Errorf("ReassignTrackByID: %w", err)
	}
	return nil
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
	return nil
}

const scanPersistBatchSize = 250

func (r *pgTrackRepo) PersistScannedTracks(ctx context.Context, tracks []ScannedTrackInput) error {
	if r.db == nil || len(tracks) == 0 {
		return nil
	}
	const ensureReleaseGroupSQL = `
		INSERT INTO release_groups (mbid, title, monitored)
		SELECT $1, $2, FALSE
		WHERE NOT EXISTS (SELECT 1 FROM releases WHERE mbid = $1)
		ON CONFLICT (mbid) DO NOTHING`
	const ensureReleaseSQL = `
		INSERT INTO releases (mbid, release_group_mbid, title, artist_credit)
		VALUES ($1, $1, $2, $3)
		ON CONFLICT (mbid) DO NOTHING`

	return r.runTx(ctx, "library_tracks upsert", func(tx dbConn) error {
		seenReleases := make(map[string]bool)
		for _, tr := range tracks {
			relMBID := domain.NormalizeMBID(tr.ReleaseMBID)
			if !domain.IsValidMBID(relMBID) || seenReleases[relMBID] {
				continue
			}
			seenReleases[relMBID] = true
			albumTitle := domain.FirstNonEmpty(tr.AlbumTitle, "Unknown Album")
			artistCredit := domain.FirstNonEmpty(tr.ArtistCredit, tr.AlbumArtist, "Unknown Artist")
			if _, err := tx.ExecContext(ctx, ensureReleaseGroupSQL, relMBID, albumTitle); err != nil {
				return fmt.Errorf("ensure release_group for %s: %w", relMBID, err)
			}
			if _, err := tx.ExecContext(ctx, ensureReleaseSQL, relMBID, albumTitle, artistCredit); err != nil {
				return fmt.Errorf("ensure release for %s: %w", relMBID, err)
			}
		}

		for start := 0; start < len(tracks); start += scanPersistBatchSize {
			end := min(start+scanPersistBatchSize, len(tracks))
			if err := upsertTrackBatch(ctx, tx, tracks[start:end]); err != nil {
				return err
			}
		}
		return nil
	})
}

func upsertTrackBatch(ctx context.Context, tx dbConn, batch []ScannedTrackInput) error {
	const colsPerRow = 11
	var sb strings.Builder
	sb.WriteString(`INSERT INTO library_tracks (
			path, release_mbid, recording_mbid, artist_credit,
			album_title, track_title, disc_number, track_number,
			duration_ms, read_only, search_norm, updated_at
		) VALUES `)
	args := make([]any, 0, len(batch)*colsPerRow)
	for i, tr := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		base := i * colsPerRow
		fmt.Fprintf(&sb, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,NOW())",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10, base+11)
		args = append(args,
			tr.Path,
			nullableUUIDVal(tr.ReleaseMBID),
			nullableUUIDVal(tr.RecordingMBID),
			tr.ArtistCredit,
			tr.AlbumTitle,
			tr.TrackTitle,
			tr.DiscNumber,
			tr.TrackNumber,
			nullablePositiveIntVal(tr.DurationMS),
			tr.ReadOnly,
			domain.FoldSearchText(tr.ArtistCredit+" "+tr.AlbumArtist+" "+tr.AlbumTitle+" "+tr.TrackTitle),
		)
	}
	sb.WriteString(` ON CONFLICT (path) DO UPDATE SET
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
			updated_at     = NOW()`)
	if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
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
	return nil
}

func upsertTrackMetaBatch(ctx context.Context, db dbConn, batch []ScannedTrackInput) error {
	const colsPerRow = 12
	var sb strings.Builder
	sb.WriteString(`INSERT INTO library_track_meta (
			path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes,
			genres, release_group_mbid, release_track_mbid, album_artist, year, mtime_ns, updated_at
		) VALUES `)
	args := make([]any, 0, len(batch)*colsPerRow)
	for i, tr := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		base := i * colsPerRow
		fmt.Fprintf(&sb, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,NOW())",
			base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8, base+9, base+10, base+11, base+12)
		args = append(args,
			tr.Path, tr.Format, tr.BitrateKbps, tr.BitDepth, tr.SampleRate, tr.SizeBytes,
			tr.Genres, tr.ReleaseGroupMBID, tr.ReleaseTrackMBID,
			strings.TrimSpace(tr.AlbumArtist), tr.Year, tr.MtimeNs,
		)
	}
	sb.WriteString(` ON CONFLICT (path) DO UPDATE SET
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
			updated_at         = NOW()`)
	if _, err := db.ExecContext(ctx, sb.String(), args...); err != nil {
		return fmt.Errorf("upsert library_track_meta batch (%d): %w", len(batch), err)
	}
	return nil
}

func (r *pgTrackRepo) PruneMissingTracks(ctx context.Context, paths []string) (int64, error) {
	if r.db == nil || len(paths) == 0 {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `DELETE FROM library_tracks WHERE NOT (path = ANY($1))`, pq.Array(paths))
	if err != nil {
		return 0, fmt.Errorf("prune missing library_tracks: %w", err)
	}
	n, _ := res.RowsAffected()
	if _, err := r.db.ExecContext(ctx, `DELETE FROM library_track_meta WHERE NOT (path = ANY($1))`, pq.Array(paths)); err != nil {
		return n, fmt.Errorf("prune missing library_track_meta: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM loudness_cache WHERE NOT (path = ANY($1))`, pq.Array(paths)); err != nil {
		return n, fmt.Errorf("prune missing loudness_cache: %w", err)
	}
	return n, nil
}

func (r *pgTrackRepo) PruneMissingTracksForRoot(ctx context.Context, root string, rootPaths []string) (int64, error) {
	if r.db == nil || len(rootPaths) == 0 {
		return 0, nil
	}
	prefix := root + "/"
	escapedPrefix := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix) + "%"
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM library_tracks
		WHERE (path = $1 OR path LIKE $2 ESCAPE '\') AND NOT (path = ANY($3))`,
		root, escapedPrefix, pq.Array(rootPaths))
	if err != nil {
		return 0, fmt.Errorf("prune missing library_tracks for %s: %w", root, err)
	}
	n, _ := res.RowsAffected()
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM library_track_meta
		WHERE (path = $1 OR path LIKE $2 ESCAPE '\') AND NOT (path = ANY($3))`,
		root, escapedPrefix, pq.Array(rootPaths)); err != nil {
		return n, fmt.Errorf("prune missing library_track_meta for %s: %w", root, err)
	}
	if _, err := r.db.ExecContext(ctx, `
		DELETE FROM loudness_cache
		WHERE (path = $1 OR path LIKE $2 ESCAPE '\') AND NOT (path = ANY($3))`,
		root, escapedPrefix, pq.Array(rootPaths)); err != nil {
		return n, fmt.Errorf("prune missing loudness_cache for %s: %w", root, err)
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

func nullablePositiveIntVal(v int) sql.NullInt32 {
	if v <= 0 {
		return sql.NullInt32{}
	}
	return sql.NullInt32{Int32: int32(v), Valid: true}
}
