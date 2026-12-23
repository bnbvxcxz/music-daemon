-- Dedicated partial index for missing release MBID health counts and pagination.
CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_release_mbid
    ON library_tracks (id)
    WHERE release_mbid IS NULL AND ignore_mb_matching = FALSE;
