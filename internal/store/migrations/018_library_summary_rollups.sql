-- Pre-aggregated library summary rollups for fast paginated browsing at 500k+ scale.

CREATE TABLE IF NOT EXISTS library_album_summaries (
    album_key          TEXT PRIMARY KEY,
    first_track_id     BIGINT NOT NULL,
    first_track_path   TEXT NOT NULL,
    release_mbid       TEXT NOT NULL DEFAULT '',
    release_group_mbid TEXT NOT NULL DEFAULT '',
    album_artist       TEXT NOT NULL DEFAULT 'Unknown Artist',
    title              TEXT NOT NULL DEFAULT 'Unknown Album',
    year               INTEGER NOT NULL DEFAULT 0,
    track_count        INTEGER NOT NULL DEFAULT 0,
    disc_count         INTEGER NOT NULL DEFAULT 1,
    read_only          BOOLEAN NOT NULL DEFAULT FALSE,
    bitrate_kbps       INTEGER NOT NULL DEFAULT 0,
    bit_depth          INTEGER NOT NULL DEFAULT 0,
    sample_rate        INTEGER NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ctime              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_lib_album_sum_last_added
    ON library_album_summaries (created_at DESC, LOWER(title) ASC);
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_ctime
    ON library_album_summaries (ctime DESC, LOWER(title) ASC);
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_artist
    ON library_album_summaries (LOWER(album_artist), LOWER(title));
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_year
    ON library_album_summaries (year DESC, LOWER(title) ASC);
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_title
    ON library_album_summaries (LOWER(title), LOWER(album_artist));
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_title_trgm
    ON library_album_summaries USING gin (LOWER(title) gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_lib_album_sum_artist_trgm
    ON library_album_summaries USING gin (LOWER(album_artist) gin_trgm_ops);

CREATE TABLE IF NOT EXISTS library_artist_summaries (
    artist_key  TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    album_count INTEGER NOT NULL DEFAULT 0,
    track_count INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ctime       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_lib_artist_sum_name
    ON library_artist_summaries (LOWER(name));
CREATE INDEX IF NOT EXISTS idx_lib_artist_sum_last_added
    ON library_artist_summaries (created_at DESC, LOWER(name) ASC);
CREATE INDEX IF NOT EXISTS idx_lib_artist_sum_ctime
    ON library_artist_summaries (ctime DESC, LOWER(name) ASC);
CREATE INDEX IF NOT EXISTS idx_lib_artist_sum_name_trgm
    ON library_artist_summaries USING gin (LOWER(name) gin_trgm_ops);

CREATE TABLE IF NOT EXISTS library_genre_summaries (
    name        TEXT PRIMARY KEY,
    album_count INTEGER NOT NULL DEFAULT 0,
    track_count INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_lib_genre_sum_rank
    ON library_genre_summaries (track_count DESC, LOWER(name) ASC);

-- Idempotent backfill for existing pgdata volumes.
INSERT INTO library_album_summaries (
    album_key, first_track_id, first_track_path, release_mbid, release_group_mbid,
    album_artist, title, year, track_count, disc_count, read_only,
    bitrate_kbps, bit_depth, sample_rate, created_at, ctime
)
SELECT
    CASE
        WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
        ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
    END AS album_key,
    MIN(lt.id),
    MIN(lt.path),
    COALESCE(MAX(lt.release_mbid::text), ''),
    COALESCE(MAX(m.release_group_mbid), ''),
    COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist'),
    COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album'),
    COALESCE(MAX(m.year), 0),
    COUNT(*)::int,
    GREATEST(1, COUNT(DISTINCT NULLIF(lt.disc_number, 0)))::int,
    BOOL_AND(lt.read_only),
    COALESCE(MAX(m.bitrate_kbps), 0),
    COALESCE(MAX(m.bit_depth), 0),
    COALESCE(MAX(m.sample_rate), 0),
    MAX(lt.created_at),
    MAX(COALESCE(m.ctime, lt.created_at))
FROM library_tracks lt
LEFT JOIN library_track_meta m ON m.path = lt.path
GROUP BY 1
ON CONFLICT (album_key) DO UPDATE SET
    first_track_id = EXCLUDED.first_track_id,
    first_track_path = EXCLUDED.first_track_path,
    release_mbid = EXCLUDED.release_mbid,
    release_group_mbid = EXCLUDED.release_group_mbid,
    album_artist = EXCLUDED.album_artist,
    title = EXCLUDED.title,
    year = EXCLUDED.year,
    track_count = EXCLUDED.track_count,
    disc_count = EXCLUDED.disc_count,
    read_only = EXCLUDED.read_only,
    bitrate_kbps = EXCLUDED.bitrate_kbps,
    bit_depth = EXCLUDED.bit_depth,
    sample_rate = EXCLUDED.sample_rate,
    created_at = EXCLUDED.created_at,
    ctime = EXCLUDED.ctime;

INSERT INTO library_artist_summaries (artist_key, name, album_count, track_count, created_at, ctime)
SELECT
    LOWER(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')) AS artist_key,
    MIN(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')),
    COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
    COUNT(*)::int,
    MAX(lt.created_at),
    MAX(COALESCE(m.ctime, lt.created_at))
FROM library_tracks lt
LEFT JOIN library_track_meta m ON m.path = lt.path
GROUP BY 1
ON CONFLICT (artist_key) DO UPDATE SET
    name = EXCLUDED.name,
    album_count = EXCLUDED.album_count,
    track_count = EXCLUDED.track_count,
    created_at = EXCLUDED.created_at,
    ctime = EXCLUDED.ctime;

INSERT INTO library_genre_summaries (name, album_count, track_count)
SELECT
    TRIM(g) AS name,
    COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
    COUNT(*)::int
FROM library_tracks lt
JOIN library_track_meta m ON m.path = lt.path
CROSS JOIN LATERAL string_to_table(replace(m.genres, ';', ','), ',') AS g
WHERE m.genres <> '' AND TRIM(g) <> ''
GROUP BY 1
ON CONFLICT (name) DO UPDATE SET
    album_count = EXCLUDED.album_count,
    track_count = EXCLUDED.track_count;
