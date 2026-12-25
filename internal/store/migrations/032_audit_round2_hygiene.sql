-- Drop duplicate title index, unused external_link_cache, and add missing scale indexes.
DROP INDEX IF EXISTS idx_library_tracks_title_lower;
DROP TABLE IF EXISTS external_link_cache;

CREATE INDEX IF NOT EXISTS idx_jobs_wanted_id
    ON jobs ((payload->>'wanted_id'))
    WHERE payload ? 'wanted_id';

CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_transfer_id
    ON slskd_transfer_history (transfer_id);

CREATE INDEX IF NOT EXISTS idx_wanted_items_artist_title_lower
    ON wanted_items (LOWER(artist_name), LOWER(title));

CREATE INDEX IF NOT EXISTS idx_wanted_items_artist_trgm
    ON wanted_items USING gin (LOWER(artist_name) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_wanted_items_title_trgm
    ON wanted_items USING gin (LOWER(title) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_audit_log_created_at
    ON audit_log (created_at DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_target
    ON audit_log (target);

CREATE INDEX IF NOT EXISTS idx_release_groups_first_release_date
    ON release_groups (first_release_date DESC);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade
    ON track_lyrics_meta (path)
    WHERE lyric_tier IN ('none', 'plain', 'synced');
