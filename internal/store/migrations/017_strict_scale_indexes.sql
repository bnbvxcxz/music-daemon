-- Strict 500k scale indexes across library_tracks, jobs, wanted_items, and audit_log.

CREATE INDEX IF NOT EXISTS idx_library_tracks_artist_sort
    ON library_tracks (LOWER(artist_credit), LOWER(album_title), disc_number, track_number, id);

CREATE INDEX IF NOT EXISTS idx_library_tracks_track_title_trgm
    ON library_tracks USING gin (LOWER(track_title) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_mbid
    ON library_tracks (id)
    WHERE (release_mbid IS NULL OR recording_mbid IS NULL) AND ignore_mb_matching = FALSE;

CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_tags
    ON library_tracks (id)
    WHERE artist_credit IN ('', 'Unknown Artist')
       OR album_title IN ('', 'Unknown Album')
       OR track_number <= 0;

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_path
    ON library_tracks (LOWER(path));

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_basename
    ON library_tracks (LOWER(regexp_replace(path, '^.*/', '')));

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_artist_title
    ON library_tracks ((LOWER(COALESCE(artist_credit, '')) || '|' || LOWER(COALESCE(track_title, ''))));

CREATE INDEX IF NOT EXISTS idx_library_tracks_path_prefix
    ON library_tracks (path text_pattern_ops);

CREATE INDEX IF NOT EXISTS idx_jobs_status_id
    ON jobs (status, id DESC);

CREATE INDEX IF NOT EXISTS idx_jobs_updated_id
    ON jobs (updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_wanted_items_status_id
    ON wanted_items (status, id DESC);

CREATE INDEX IF NOT EXISTS idx_wanted_items_active_updated
    ON wanted_items (updated_at DESC, id DESC)
    WHERE status IN ('pending', 'queued', 'searching', 'downloading', 'failed', 'error');

CREATE INDEX IF NOT EXISTS idx_audit_log_action_id
    ON audit_log (action, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_actor_id
    ON audit_log (actor, id DESC);
