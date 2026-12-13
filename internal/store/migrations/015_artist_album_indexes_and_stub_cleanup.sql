-- Clean remaining poisoned stub rows where release_group_mbid equals release mbid.
UPDATE releases
SET release_group_mbid = NULL
WHERE release_group_mbid = mbid;

-- Add lower(...) B-tree and pg_trgm GIN indexes on artist/album columns for fast library lookups.
CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_artist_credit
    ON library_tracks (LOWER(artist_credit));

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_album_title
    ON library_tracks (LOWER(album_title));

CREATE INDEX IF NOT EXISTS idx_library_tracks_artist_credit_trgm
    ON library_tracks USING gin (LOWER(artist_credit) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_library_tracks_album_title_trgm
    ON library_tracks USING gin (LOWER(album_title) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_library_track_meta_lower_album_artist
    ON library_track_meta (LOWER(album_artist));

CREATE INDEX IF NOT EXISTS idx_library_track_meta_album_artist_trgm
    ON library_track_meta USING gin (LOWER(album_artist) gin_trgm_ops);
