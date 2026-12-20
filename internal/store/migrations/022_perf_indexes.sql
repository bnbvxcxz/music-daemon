-- Performance indexes for artist lookup, keyset track sorting, cutoff filtering, and entity cache pruning.

CREATE INDEX IF NOT EXISTS idx_artists_lower_name
    ON artists (LOWER(name));

CREATE INDEX IF NOT EXISTS idx_library_tracks_title_lower_id
    ON library_tracks (LOWER(track_title), id);

CREATE INDEX IF NOT EXISTS idx_library_tracks_artist_sort_id
    ON library_tracks (LOWER(artist_credit), id);

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_album_title_id
    ON library_tracks (LOWER(album_title), id);

CREATE INDEX IF NOT EXISTS idx_library_tracks_cutoff_active
    ON library_tracks (id)
    WHERE ignore_cutoff = FALSE;

CREATE INDEX IF NOT EXISTS idx_mb_entity_cache_last_accessed
    ON mb_entity_cache (last_accessed_at DESC);
