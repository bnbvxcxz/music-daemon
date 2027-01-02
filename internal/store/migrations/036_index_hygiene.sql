-- Fix collided track_lyrics_meta index name, drop redundant/low-selectivity indexes,
-- add missing indexes for job pruning & transfer history, and guard jobs active wanted_id index.

-- 1. Create partial index that collided with 028's idx_track_lyrics_meta_upgrade.
CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade_path
    ON track_lyrics_meta (path)
    WHERE lyric_tier IN ('none', 'plain', 'synced');

-- 2. Drop redundant/low-selectivity indexes.
DROP INDEX IF EXISTS idx_library_tracks_lower_artist_credit;
DROP INDEX IF EXISTS idx_library_tracks_lower_album_title;
DROP INDEX IF EXISTS idx_library_tracks_cutoff_active;
DROP INDEX IF EXISTS idx_wanted_items_status;

-- 3. Add missing indexes.
CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_created_at
    ON slskd_transfer_history (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_jobs_completed_updated_at
    ON jobs (updated_at)
    WHERE status = 'completed';

CREATE INDEX IF NOT EXISTS idx_jobs_failed_updated_at
    ON jobs (updated_at DESC, id DESC)
    WHERE status = 'failed';

-- 4. Replace unguarded ((payload->>'wanted_id')::bigint) index with text-typed expression.
DROP INDEX IF EXISTS idx_jobs_active_wanted_id;
CREATE INDEX IF NOT EXISTS idx_jobs_active_wanted_id
    ON jobs ((payload->>'wanted_id'))
    WHERE status IN ('pending', 'running') AND payload ? 'wanted_id';
