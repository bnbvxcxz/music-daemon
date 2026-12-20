CREATE INDEX IF NOT EXISTS idx_library_tracks_zero_duration
    ON library_tracks (id)
    WHERE duration_ms IS NULL OR duration_ms <= 0;
