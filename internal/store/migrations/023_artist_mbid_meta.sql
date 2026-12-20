-- Persist artist_mbid and album_artist_mbid in library_track_meta for read-only and fast DB-backed artist matching.
ALTER TABLE library_track_meta
    ADD COLUMN IF NOT EXISTS artist_mbid       TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS album_artist_mbid TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_library_track_meta_artist_mbid
    ON library_track_meta (artist_mbid)
    WHERE artist_mbid <> '';

CREATE INDEX IF NOT EXISTS idx_library_track_meta_album_artist_mbid
    ON library_track_meta (album_artist_mbid)
    WHERE album_artist_mbid <> '';
