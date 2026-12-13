-- Accelerate case-insensitive substring searches on tracks and artists.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX IF NOT EXISTS idx_library_tracks_search_norm_trgm
    ON library_tracks USING gin (search_norm gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_artists_name_trgm
    ON artists USING gin (name gin_trgm_ops);
