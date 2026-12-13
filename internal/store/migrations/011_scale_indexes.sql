-- Scale indexes for 250k+ track libraries.
CREATE INDEX IF NOT EXISTS idx_library_tracks_recording_mbid
    ON library_tracks (recording_mbid)
    WHERE recording_mbid IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_library_tracks_created_at_id
    ON library_tracks (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_library_tracks_unmatched
    ON library_tracks (id)
    WHERE release_mbid IS NULL;

CREATE INDEX IF NOT EXISTS idx_library_track_meta_rg_mbid
    ON library_track_meta (release_group_mbid)
    WHERE release_group_mbid <> '';

CREATE INDEX IF NOT EXISTS idx_library_track_meta_genres_trgm
    ON library_track_meta USING gin (LOWER(genres) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_library_track_meta_ctime
    ON library_track_meta (ctime DESC);

CREATE INDEX IF NOT EXISTS idx_jobs_active_wanted_id
    ON jobs (((payload->>'wanted_id')::bigint))
    WHERE status IN ('pending', 'running') AND payload ? 'wanted_id';
