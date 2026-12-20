-- Persist cover presence on library_album_summaries and pre-aggregate format/quality/stats rollups.

ALTER TABLE library_album_summaries
    ADD COLUMN IF NOT EXISTS has_cover BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_lib_album_sum_missing_cover
    ON library_album_summaries (LOWER(album_artist), LOWER(title))
    WHERE has_cover = FALSE;

CREATE TABLE IF NOT EXISTS library_quality_summaries (
    format        TEXT NOT NULL DEFAULT '',
    bitrate_kbps  INTEGER NOT NULL DEFAULT 0,
    bit_depth     INTEGER NOT NULL DEFAULT 0,
    sample_rate   INTEGER NOT NULL DEFAULT 0,
    ignore_cutoff BOOLEAN NOT NULL DEFAULT FALSE,
    track_count   INTEGER NOT NULL DEFAULT 0,
    total_bytes   BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff)
);

CREATE TABLE IF NOT EXISTS library_stats_rollup (
    id                INTEGER PRIMARY KEY DEFAULT 1,
    total_tracks      INTEGER NOT NULL DEFAULT 0,
    total_bytes       BIGINT NOT NULL DEFAULT 0,
    total_duration_ms BIGINT NOT NULL DEFAULT 0,
    lossless_tracks   INTEGER NOT NULL DEFAULT 0,
    lossy_tracks      INTEGER NOT NULL DEFAULT 0,
    synced_lyrics     INTEGER NOT NULL DEFAULT 0,
    plain_lyrics      INTEGER NOT NULL DEFAULT 0,
    starred_tracks    INTEGER NOT NULL DEFAULT 0
);

INSERT INTO library_quality_summaries (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff, track_count, total_bytes)
SELECT
    LOWER(COALESCE(NULLIF(m.format, ''), '')),
    COALESCE(m.bitrate_kbps, 0),
    COALESCE(m.bit_depth, 0),
    COALESCE(m.sample_rate, 0),
    COALESCE(lt.ignore_cutoff, FALSE),
    COUNT(*)::int,
    COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint
FROM library_tracks lt
LEFT JOIN library_track_meta m ON m.path = lt.path
GROUP BY 1, 2, 3, 4, 5
ON CONFLICT (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff) DO UPDATE SET
    track_count = EXCLUDED.track_count,
    total_bytes = EXCLUDED.total_bytes;

INSERT INTO library_stats_rollup (
    id, total_tracks, total_bytes, total_duration_ms,
    lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks
)
SELECT
    1,
    COUNT(*)::int,
    COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint,
    COALESCE(SUM(COALESCE(lt.duration_ms, 0)), 0)::bigint,
    COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac'))::int,
    COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) NOT IN ('', 'flac', 'wav', 'alac'))::int,
    COUNT(*) FILTER (WHERE lt.lyric_status = 'synced')::int,
    COUNT(*) FILTER (WHERE lt.lyric_status = 'plain')::int,
    COUNT(*) FILTER (WHERE lt.starred = TRUE)::int
FROM library_tracks lt
LEFT JOIN library_track_meta m ON m.path = lt.path
ON CONFLICT (id) DO UPDATE SET
    total_tracks = EXCLUDED.total_tracks,
    total_bytes = EXCLUDED.total_bytes,
    total_duration_ms = EXCLUDED.total_duration_ms,
    lossless_tracks = EXCLUDED.lossless_tracks,
    lossy_tracks = EXCLUDED.lossy_tracks,
    synced_lyrics = EXCLUDED.synced_lyrics,
    plain_lyrics = EXCLUDED.plain_lyrics,
    starred_tracks = EXCLUDED.starred_tracks;
