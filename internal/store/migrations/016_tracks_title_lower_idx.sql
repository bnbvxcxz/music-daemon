-- Add composite B-tree index on (LOWER(track_title), id) for fast paginated track sorting.
CREATE INDEX IF NOT EXISTS idx_library_tracks_title_lower
    ON library_tracks (LOWER(track_title), id);
