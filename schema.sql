-- PostgreSQL schema for music-daemon: MusicBrainz entities, unified wanted queue,
-- lease-based job queue, and indexed library tracks.

CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS artists (
    mbid            UUID PRIMARY KEY,
    name            TEXT NOT NULL,
    monitored       BOOLEAN NOT NULL DEFAULT TRUE,
    last_checked_at TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Release groups are tracked separately from specific pressings so artist monitoring
-- deduplicates at the album/EP/single level without pinning a single release early.
CREATE TABLE IF NOT EXISTS release_groups (
    mbid               UUID PRIMARY KEY,
    artist_mbid        UUID REFERENCES artists(mbid) ON DELETE SET NULL,
    title              TEXT NOT NULL,
    primary_type       TEXT,
    secondary_types    TEXT[] NOT NULL DEFAULT '{}',
    first_release_date TEXT,
    monitored          BOOLEAN NOT NULL DEFAULT FALSE,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_release_groups_artist_mbid
    ON release_groups (artist_mbid);

CREATE TABLE IF NOT EXISTS releases (
    mbid                UUID PRIMARY KEY,
    release_group_mbid  UUID NOT NULL REFERENCES release_groups(mbid) ON DELETE CASCADE,
    title               TEXT NOT NULL,
    artist_credit       TEXT NOT NULL,
    country             TEXT,
    status              TEXT,
    format              TEXT,
    release_date        TEXT,
    catalog_number      TEXT,
    label               TEXT,
    pseudo_release_mbid UUID,
    track_count         INTEGER NOT NULL DEFAULT 0,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_releases_release_group_mbid
    ON releases (release_group_mbid);

-- Unified wanted queue for both full releases and standalone recordings (loosies).
CREATE TABLE IF NOT EXISTS wanted_items (
    id              BIGSERIAL PRIMARY KEY,
    kind            TEXT NOT NULL CHECK (kind IN ('release', 'recording')),
    release_mbid    UUID NULL REFERENCES releases(mbid) ON DELETE SET NULL,
    recording_mbid  UUID NULL,
    artist_name     TEXT NOT NULL,
    title           TEXT NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'searching', 'downloading', 'staged', 'imported', 'failed')),
    slskd_search_id TEXT,
    slskd_username  TEXT,
    staged_path     TEXT,
    failed_peers    TEXT[] NOT NULL DEFAULT '{}',
    last_error      TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_wanted_items_status
    ON wanted_items (status);

CREATE INDEX IF NOT EXISTS idx_wanted_items_release_mbid
    ON wanted_items (release_mbid)
    WHERE release_mbid IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_wanted_items_recording_mbid
    ON wanted_items (recording_mbid)
    WHERE recording_mbid IS NOT NULL;

-- Background jobs claimed via FOR UPDATE SKIP LOCKED and protected by lease_expires_at.
CREATE TABLE IF NOT EXISTS jobs (
    id               BIGSERIAL PRIMARY KEY,
    kind             TEXT NOT NULL,
    payload          JSONB NOT NULL DEFAULT '{}'::jsonb,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK (status IN ('pending', 'running', 'completed', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    max_attempts     INTEGER NOT NULL DEFAULT 3,
    run_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    lease_expires_at TIMESTAMPTZ,
    last_error       TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_jobs_claimable
    ON jobs (run_at, id)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_jobs_running_lease
    ON jobs (lease_expires_at)
    WHERE status = 'running';

-- Indexed local audio files across writable /music and read-only /vg-ost trees.
CREATE TABLE IF NOT EXISTS library_tracks (
    id               BIGSERIAL PRIMARY KEY,
    path             TEXT NOT NULL UNIQUE,
    release_mbid     UUID REFERENCES releases(mbid) ON DELETE SET NULL,
    recording_mbid   UUID,
    artist_credit    TEXT,
    album_title      TEXT,
    track_title      TEXT,
    disc_number      INTEGER NOT NULL DEFAULT 1,
    track_number     INTEGER NOT NULL DEFAULT 0,
    duration_ms      INTEGER,
    read_only        BOOLEAN NOT NULL DEFAULT FALSE,
    lyric_status     TEXT CHECK (lyric_status IN ('synced', 'plain', 'instrumental', 'not_found')),
    lyric_checked_at TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_library_tracks_release_mbid
    ON library_tracks (release_mbid)
    WHERE release_mbid IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_library_tracks_lyric_backfill
    ON library_tracks (lyric_status, lyric_checked_at);

CREATE TABLE IF NOT EXISTS daemon_state (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS library_track_meta (
    path               TEXT PRIMARY KEY,
    format             TEXT NOT NULL DEFAULT '',
    bitrate_kbps       INTEGER NOT NULL DEFAULT 0,
    bit_depth          INTEGER NOT NULL DEFAULT 0,
    sample_rate        INTEGER NOT NULL DEFAULT 0,
    size_bytes         BIGINT NOT NULL DEFAULT 0,
    genres             TEXT NOT NULL DEFAULT '',
    release_group_mbid TEXT NOT NULL DEFAULT '',
    release_track_mbid TEXT NOT NULL DEFAULT '',
    album_artist       TEXT NOT NULL DEFAULT '',
    year               INTEGER NOT NULL DEFAULT 0,
    ctime              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS audit_log (
    id           BIGSERIAL PRIMARY KEY,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    action       TEXT NOT NULL,
    target       TEXT NOT NULL,
    detail       TEXT NOT NULL DEFAULT '',
    undo_kind    TEXT NOT NULL DEFAULT '',
    undo_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    actor        TEXT NOT NULL DEFAULT '',
    reverted     BOOLEAN NOT NULL DEFAULT FALSE
);
-- Additive migration 002: persistent rejected_sources cooldown and slskd_peer_reputation.

CREATE TABLE IF NOT EXISTS rejected_sources (
    source_key     TEXT PRIMARY KEY,
    kind           TEXT NOT NULL,
    reason         TEXT NOT NULL,
    cooldown_until TIMESTAMPTZ NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_rejected_sources_cooldown
    ON rejected_sources (cooldown_until);

CREATE TABLE IF NOT EXISTS slskd_peer_reputation (
    username         TEXT PRIMARY KEY,
    success_count    INTEGER NOT NULL DEFAULT 0,
    failure_count    INTEGER NOT NULL DEFAULT 0,
    quarantine_count INTEGER NOT NULL DEFAULT 0,
    last_error       TEXT,
    cooldown_until   TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- Add per-track cutoff upgrade lock (ignore_cutoff) on library_tracks.
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS ignore_cutoff BOOLEAN NOT NULL DEFAULT FALSE;
-- Stat-keyed loudness cache for ReplayGain measurements.
CREATE TABLE IF NOT EXISTS loudness_cache (
    path       TEXT PRIMARY KEY,
    size_bytes BIGINT NOT NULL,
    mtime_ns   BIGINT NOT NULL,
    gain_db    TEXT NOT NULL,
    peak       TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- Add starred flag on library_tracks and scheduled import_lists table.
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS starred BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS import_lists (
    id             BIGSERIAL PRIMARY KEY,
    name           TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('listenbrainz', 'lastfm', 'm3u')),
    source         TEXT NOT NULL,
    enabled        BOOLEAN NOT NULL DEFAULT TRUE,
    last_synced_at TIMESTAMPTZ,
    last_error     TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- Persistent upstream provider rate-limit budget, external link cache, user accounts, actor attribution, and folded search index.
CREATE TABLE IF NOT EXISTS metadata_provider_budget (
    provider           TEXT PRIMARY KEY,
    next_request_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rate_limited_until TIMESTAMPTZ,
    forbidden_until    TIMESTAMPTZ,
    last_status        INT NOT NULL DEFAULT 0,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS external_link_cache (
    url_hash    TEXT PRIMARY KEY,
    source_url  TEXT NOT NULL,
    kind        TEXT NOT NULL,
    mbid        TEXT NOT NULL,
    title       TEXT NOT NULL DEFAULT '',
    artist_name TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS requested_by TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS actor TEXT NOT NULL DEFAULT '';
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS search_norm TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_library_tracks_search_norm ON library_tracks (search_norm);
-- Smart persistent MusicBrainz entity cache + typed release_group support on wanted_items.
CREATE TABLE IF NOT EXISTS mb_entity_cache (
    kind             TEXT NOT NULL,
    mbid             TEXT NOT NULL,
    payload_json     TEXT NOT NULL,
    cached_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_accessed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    hit_count        INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (kind, mbid)
);

CREATE INDEX IF NOT EXISTS idx_mb_entity_cache_prune
    ON mb_entity_cache (cached_at, hit_count);

ALTER TABLE wanted_items DROP CONSTRAINT IF EXISTS wanted_items_kind_check;
ALTER TABLE wanted_items ADD CONSTRAINT wanted_items_kind_check
    CHECK (kind IN ('release', 'release_group', 'recording'));
ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS release_group_mbid UUID NULL;
CREATE INDEX IF NOT EXISTS idx_wanted_items_rg_mbid
    ON wanted_items (release_group_mbid)
    WHERE release_group_mbid IS NOT NULL;
-- Accelerate case-insensitive substring searches on tracks and artists.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX IF NOT EXISTS idx_library_tracks_search_norm_trgm
    ON library_tracks USING gin (search_norm gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_artists_name_trgm
    ON artists USING gin (name gin_trgm_ops);
ALTER TABLE library_track_meta ADD COLUMN IF NOT EXISTS mtime_ns BIGINT NOT NULL DEFAULT 0;
ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS retry_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ NULL;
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
ALTER TABLE slskd_peer_reputation
    ADD COLUMN IF NOT EXISTS cooldown_step INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_slskd_peer_reputation_cooldown
    ON slskd_peer_reputation (cooldown_until)
    WHERE cooldown_until IS NOT NULL;
-- Add per-track MusicBrainz matching opt-out flag (ignore_mb_matching) on library_tracks.
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS ignore_mb_matching BOOLEAN NOT NULL DEFAULT FALSE;
-- Allow unhydrated release stub rows to omit release_group_mbid instead of
-- storing release_mbid as a bogus self-referential release_group_mbid.
ALTER TABLE releases ALTER COLUMN release_group_mbid DROP NOT NULL;

UPDATE releases
SET release_group_mbid = NULL
WHERE release_group_mbid = mbid
  AND track_count = 0
  AND country IS NULL
  AND status IS NULL
  AND format IS NULL;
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
-- Add composite B-tree index on (LOWER(track_title), id) for fast paginated track sorting.
CREATE INDEX IF NOT EXISTS idx_library_tracks_title_lower
    ON library_tracks (LOWER(track_title), id);
-- Strict 500k scale indexes across library_tracks, jobs, wanted_items, and audit_log.

CREATE INDEX IF NOT EXISTS idx_library_tracks_artist_sort
    ON library_tracks (LOWER(artist_credit), LOWER(album_title), disc_number, track_number, id);

CREATE INDEX IF NOT EXISTS idx_library_tracks_track_title_trgm
    ON library_tracks USING gin (LOWER(track_title) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_mbid
    ON library_tracks (id)
    WHERE (release_mbid IS NULL OR recording_mbid IS NULL) AND ignore_mb_matching = FALSE;

CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_tags
    ON library_tracks (id)
    WHERE artist_credit IN ('', 'Unknown Artist')
       OR album_title IN ('', 'Unknown Album')
       OR track_number <= 0;

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_path
    ON library_tracks (LOWER(path));

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_basename
    ON library_tracks (LOWER(regexp_replace(path, '^.*/', '')));

CREATE INDEX IF NOT EXISTS idx_library_tracks_lower_artist_title
    ON library_tracks ((LOWER(COALESCE(artist_credit, '')) || '|' || LOWER(COALESCE(track_title, ''))));

CREATE INDEX IF NOT EXISTS idx_library_tracks_path_prefix
    ON library_tracks (path text_pattern_ops);

CREATE INDEX IF NOT EXISTS idx_jobs_status_id
    ON jobs (status, id DESC);

CREATE INDEX IF NOT EXISTS idx_jobs_updated_id
    ON jobs (updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_wanted_items_status_id
    ON wanted_items (status, id DESC);

CREATE INDEX IF NOT EXISTS idx_wanted_items_active_updated
    ON wanted_items (updated_at DESC, id DESC)
    WHERE status IN ('pending', 'queued', 'searching', 'downloading', 'failed', 'error');

CREATE INDEX IF NOT EXISTS idx_audit_log_action_id
    ON audit_log (action, id DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_actor_id
    ON audit_log (actor, id DESC);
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
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;
CREATE INDEX IF NOT EXISTS idx_library_tracks_zero_duration
    ON library_tracks (id)
    WHERE duration_ms IS NULL OR duration_ms <= 0;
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
-- Persist per-transfer slskd attempt history for cleanup and peer-history diagnostics.
CREATE TABLE IF NOT EXISTS slskd_transfer_history (
    id                 BIGSERIAL PRIMARY KEY,
    wanted_id          BIGINT NOT NULL DEFAULT 0,
    username           TEXT NOT NULL DEFAULT '',
    remote_filename    TEXT NOT NULL DEFAULT '',
    transfer_id        TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL DEFAULT '',
    reason             TEXT NOT NULL DEFAULT '',
    source_path        TEXT NOT NULL DEFAULT '',
    final_path         TEXT NOT NULL DEFAULT '',
    actual_duration_ms INTEGER NOT NULL DEFAULT 0,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    cleaned_at         TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_wanted_id
    ON slskd_transfer_history (wanted_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_username
    ON slskd_transfer_history (username, created_at DESC);
-- Track consecutive 503 responses on metadata_provider_budget for jittered exponential backoff.
ALTER TABLE metadata_provider_budget
    ADD COLUMN IF NOT EXISTS consec_503 INT NOT NULL DEFAULT 0;
-- Persist distributed leases for metadata refresh jobs so overlapping workers do not stomp each other.
CREATE TABLE IF NOT EXISTS metadata_refresh_leases (
    lease_key  TEXT PRIMARY KEY,
    owner_id   TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_metadata_refresh_leases_expires_at
    ON metadata_refresh_leases (expires_at);
-- Dedicated partial index for missing release MBID health counts and pagination.
CREATE INDEX IF NOT EXISTS idx_library_tracks_missing_release_mbid
    ON library_tracks (id)
    WHERE release_mbid IS NULL AND ignore_mb_matching = FALSE;
-- Drop unused users table, promote artist_rule:* to artist_monitoring_rules,
-- add track_lyrics_meta for tiered ELRC upgrade tracking, and add indexed cover/probe
-- health columns on library_track_meta.

DROP TABLE IF EXISTS users;

CREATE TABLE IF NOT EXISTS artist_monitoring_rules (
    artist_mbid     UUID PRIMARY KEY,
    scope           TEXT NOT NULL DEFAULT 'selected',
    primary_types   TEXT[] NOT NULL DEFAULT ARRAY['Album', 'EP'],
    secondary_types TEXT[] NOT NULL DEFAULT '{}',
    quality_profile TEXT NOT NULL DEFAULT 'lossless_preferred',
    cutoff_tier     TEXT NOT NULL DEFAULT 'flac-standard',
    max_tier        TEXT NOT NULL DEFAULT '',
    tier_order      TEXT NOT NULL DEFAULT '',
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO artist_monitoring_rules (
    artist_mbid, scope, primary_types, secondary_types,
    quality_profile, cutoff_tier, max_tier, tier_order, updated_at
)
SELECT
    LOWER(SUBSTRING(ds.key FROM 13))::uuid,
    COALESCE(NULLIF(ds.value::jsonb->>'scope', ''), 'selected'),
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'primary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'primary_types'))
        ELSE '{}'::text[]
    END,
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'secondary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'secondary_types'))
        ELSE '{}'::text[]
    END,
    COALESCE(NULLIF(ds.value::jsonb->>'quality_profile', ''), 'lossless_preferred'),
    COALESCE(NULLIF(ds.value::jsonb->>'cutoff_tier', ''), 'flac-standard'),
    COALESCE(ds.value::jsonb->>'max_tier', ''),
    COALESCE(ds.value::jsonb->>'tier_order', ''),
    ds.updated_at
FROM daemon_state ds
WHERE ds.key ~ '^artist_rule:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
  AND jsonb_typeof(ds.value::jsonb) = 'object'
ON CONFLICT (artist_mbid) DO NOTHING;

CREATE TABLE IF NOT EXISTS track_lyrics_meta (
    path                    TEXT PRIMARY KEY,
    lyric_tier              TEXT NOT NULL DEFAULT 'none'
                            CHECK (lyric_tier IN ('none', 'plain', 'synced', 'enhanced')),
    provider                TEXT NOT NULL DEFAULT '',
    last_upgrade_attempt_at TIMESTAMPTZ,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade
    ON track_lyrics_meta (lyric_tier, last_upgrade_attempt_at);

ALTER TABLE library_track_meta
    ADD COLUMN IF NOT EXISTS has_cover        BOOLEAN,
    ADD COLUMN IF NOT EXISTS cover_checked_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS probe_status     TEXT NOT NULL DEFAULT ''
                             CHECK (probe_status IN ('', 'ok', 'corrupt', 'unreadable')),
    ADD COLUMN IF NOT EXISTS probe_checked_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_library_track_meta_missing_cover
    ON library_track_meta (path)
    WHERE has_cover = FALSE;

CREATE INDEX IF NOT EXISTS idx_library_track_meta_probe_status
    ON library_track_meta (probe_status)
    WHERE probe_status IN ('corrupt', 'unreadable');
-- Add reusable monitoring_presets table and explicit mode/preset_id columns on artist_monitoring_rules.

CREATE TABLE IF NOT EXISTS monitoring_presets (
    id              BIGSERIAL PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    scope           TEXT NOT NULL DEFAULT 'selected',
    primary_types   TEXT[] NOT NULL DEFAULT ARRAY['Album', 'EP'],
    secondary_types TEXT[] NOT NULL DEFAULT '{}',
    quality_profile TEXT NOT NULL DEFAULT 'lossless_preferred',
    cutoff_tier     TEXT NOT NULL DEFAULT 'flac-standard',
    max_tier        TEXT NOT NULL DEFAULT '',
    tier_order      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO monitoring_presets (name, scope, primary_types, secondary_types, quality_profile, cutoff_tier)
VALUES
    ('Album Only', 'selected', ARRAY['Album'], '{}', 'lossless_preferred', 'flac-standard'),
    ('Album + EP', 'selected', ARRAY['Album', 'EP'], '{}', 'lossless_preferred', 'flac-standard'),
    ('Album + EP + Single', 'selected', ARRAY['Album', 'EP', 'Single'], '{}', 'lossless_preferred', 'flac-standard')
ON CONFLICT (name) DO NOTHING;

ALTER TABLE artist_monitoring_rules
    ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'custom'
        CHECK (mode IN ('default', 'preset', 'custom')),
    ADD COLUMN IF NOT EXISTS preset_id BIGINT REFERENCES monitoring_presets(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_artist_monitoring_rules_preset_id
    ON artist_monitoring_rules (preset_id)
    WHERE preset_id IS NOT NULL;
-- Allow canceled and skipped statuses on wanted_items for rule-based pruning and acquire skips.
ALTER TABLE wanted_items DROP CONSTRAINT IF EXISTS wanted_items_status_check;
ALTER TABLE wanted_items ADD CONSTRAINT wanted_items_status_check
    CHECK (status IN ('pending', 'searching', 'downloading', 'staged', 'imported', 'failed', 'canceled', 'skipped'));
-- Recreate partial active/failed wanted index to match WantedActiveStatuses (pending, searching, downloading, staged) + failed.
DROP INDEX IF EXISTS idx_wanted_items_active_updated;
CREATE INDEX IF NOT EXISTS idx_wanted_items_active_updated
    ON wanted_items (updated_at DESC, id DESC)
    WHERE status IN ('pending', 'searching', 'downloading', 'staged', 'failed');
-- Drop duplicate title index, unused external_link_cache, and add missing scale indexes.
DROP INDEX IF EXISTS idx_library_tracks_title_lower;
DROP TABLE IF EXISTS external_link_cache;

CREATE INDEX IF NOT EXISTS idx_jobs_wanted_id
    ON jobs ((payload->>'wanted_id'))
    WHERE payload ? 'wanted_id';

CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_transfer_id
    ON slskd_transfer_history (transfer_id);

CREATE INDEX IF NOT EXISTS idx_wanted_items_artist_title_lower
    ON wanted_items (LOWER(artist_name), LOWER(title));

CREATE INDEX IF NOT EXISTS idx_wanted_items_artist_trgm
    ON wanted_items USING gin (LOWER(artist_name) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_wanted_items_title_trgm
    ON wanted_items USING gin (LOWER(title) gin_trgm_ops);

CREATE INDEX IF NOT EXISTS idx_audit_log_created_at
    ON audit_log (created_at DESC);

CREATE INDEX IF NOT EXISTS idx_audit_log_target
    ON audit_log (target);

CREATE INDEX IF NOT EXISTS idx_release_groups_first_release_date
    ON release_groups (first_release_date DESC);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade
    ON track_lyrics_meta (path)
    WHERE lyric_tier IN ('none', 'plain', 'synced');
-- One-time backfill of any remaining daemon_state artist_rule:* entries
-- into artist_monitoring_rules and cleanup of legacy daemon_state keys.

INSERT INTO artist_monitoring_rules (
    artist_mbid, mode, scope, primary_types, secondary_types,
    quality_profile, cutoff_tier, max_tier, tier_order, updated_at
)
SELECT
    LOWER(SUBSTRING(ds.key FROM 13))::uuid,
    'custom',
    COALESCE(NULLIF(ds.value::jsonb->>'scope', ''), 'selected'),
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'primary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'primary_types'))
        ELSE '{}'::text[]
    END,
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'secondary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'secondary_types'))
        ELSE '{}'::text[]
    END,
    COALESCE(NULLIF(ds.value::jsonb->>'quality_profile', ''), 'lossless_preferred'),
    COALESCE(NULLIF(ds.value::jsonb->>'cutoff_tier', ''), 'flac-standard'),
    COALESCE(ds.value::jsonb->>'max_tier', ''),
    COALESCE(ds.value::jsonb->>'tier_order', ''),
    ds.updated_at
FROM daemon_state ds
WHERE ds.key ~ '^artist_rule:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
  AND jsonb_typeof(ds.value::jsonb) = 'object'
ON CONFLICT (artist_mbid) DO NOTHING;

DELETE FROM daemon_state
WHERE key LIKE 'artist_rule:%';
-- Additive migration 034: distinguish explicit user rejections from automatic failures in rejected_sources.

ALTER TABLE rejected_sources
    ADD COLUMN IF NOT EXISTS explicit BOOLEAN NOT NULL DEFAULT FALSE;
-- Clean dangling artist_monitoring_rules rows and enforce ON DELETE CASCADE FK to artists(mbid).
DELETE FROM artist_monitoring_rules
WHERE artist_mbid NOT IN (SELECT mbid FROM artists);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'fk_artist_monitoring_rules_artist'
          AND conrelid = 'artist_monitoring_rules'::regclass
    ) THEN
        ALTER TABLE artist_monitoring_rules
            ADD CONSTRAINT fk_artist_monitoring_rules_artist
            FOREIGN KEY (artist_mbid) REFERENCES artists(mbid) ON DELETE CASCADE;
    END IF;
END $$;
-- Fix collided track_lyrics_meta index name, drop redundant/low-selectivity indexes,
-- add missing indexes for job pruning & transfer history, and guard jobs active wanted_id index.

-- 1. Create partial index that collided with 028's idx_track_lyrics_meta_upgrade.
CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade_path
    ON track_lyrics_meta (path)
    WHERE lyric_tier IN ('none', 'plain', 'synced');

-- 2. Drop redundant/low-selectivity indexes.
DROP INDEX IF EXISTS idx_library_tracks_lower_artist_credit;
DROP INDEX IF EXISTS idx_library_tracks_lower_album_title;
DROP INDEX IF EXISTS idx_library_tracks_cutoff_active;
DROP INDEX IF EXISTS idx_wanted_items_status;

-- 3. Add missing indexes.
CREATE INDEX IF NOT EXISTS idx_slskd_transfer_history_created_at
    ON slskd_transfer_history (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_jobs_completed_updated_at
    ON jobs (updated_at)
    WHERE status = 'completed';

CREATE INDEX IF NOT EXISTS idx_jobs_failed_updated_at
    ON jobs (updated_at DESC, id DESC)
    WHERE status = 'failed';

-- 4. Replace unguarded ((payload->>'wanted_id')::bigint) index with text-typed expression.
DROP INDEX IF EXISTS idx_jobs_active_wanted_id;
CREATE INDEX IF NOT EXISTS idx_jobs_active_wanted_id
    ON jobs ((payload->>'wanted_id'))
    WHERE status IN ('pending', 'running') AND payload ? 'wanted_id';
-- Add read_only_tracks to library_stats_rollup so GetLibraryStatsSummary can read
-- track/read-only/writable counts from the rollup row instead of scanning library_tracks.

ALTER TABLE library_stats_rollup
    ADD COLUMN IF NOT EXISTS read_only_tracks INTEGER NOT NULL DEFAULT 0;

UPDATE library_stats_rollup
SET read_only_tracks = COALESCE((
    SELECT COUNT(*)::int FROM library_tracks WHERE read_only = TRUE
), 0)
WHERE id = 1;
-- Durable Postgres-backed upload pipeline tables:
-- upload_sessions, upload_album_groups, and upload_session_tracks.

CREATE TABLE IF NOT EXISTS upload_sessions (
    id                  TEXT PRIMARY KEY,
    status              TEXT NOT NULL DEFAULT 'uploading',
    phase               TEXT NOT NULL DEFAULT 'uploading',
    message             TEXT NOT NULL DEFAULT '',
    last_error          TEXT NOT NULL DEFAULT '',
    mode                TEXT NOT NULL DEFAULT 'library',
    actor               TEXT NOT NULL DEFAULT '',
    total_bytes         BIGINT NOT NULL DEFAULT 0,
    received_bytes      BIGINT NOT NULL DEFAULT 0,
    done                INTEGER NOT NULL DEFAULT 0,
    total               INTEGER NOT NULL DEFAULT 0,
    eta_sec             INTEGER NOT NULL DEFAULT 0,
    imported_count      INTEGER NOT NULL DEFAULT 0,
    total_tracks        INTEGER NOT NULL DEFAULT 0,
    result_url          TEXT NOT NULL DEFAULT '',
    result_label        TEXT NOT NULL DEFAULT '',
    files_json          JSONB NOT NULL DEFAULT '[]'::jsonb,
    can_retry           BOOLEAN NOT NULL DEFAULT FALSE,
    can_import_unmatched BOOLEAN NOT NULL DEFAULT FALSE,
    retry_at            TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_upload_sessions_updated_at
    ON upload_sessions (updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_upload_sessions_status
    ON upload_sessions (status, updated_at DESC);

CREATE TABLE IF NOT EXISTS upload_album_groups (
    id                  BIGSERIAL PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES upload_sessions(id) ON DELETE CASCADE,
    group_key           TEXT NOT NULL,
    album_title         TEXT NOT NULL DEFAULT '',
    album_artist        TEXT NOT NULL DEFAULT '',
    year                INTEGER NOT NULL DEFAULT 0,
    genres              TEXT NOT NULL DEFAULT '',
    multi_disc          BOOLEAN NOT NULL DEFAULT FALSE,
    release_mbid        TEXT NOT NULL DEFAULT '',
    release_mbid_explicit BOOLEAN NOT NULL DEFAULT FALSE,
    duplicate_count     INTEGER NOT NULL DEFAULT 0,
    match_phase         TEXT NOT NULL DEFAULT '',
    match_step_flags    JSONB NOT NULL DEFAULT '{}'::jsonb,
    acoustid_hits_json  JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_error          TEXT NOT NULL DEFAULT '',
    can_retry           BOOLEAN NOT NULL DEFAULT FALSE,
    can_import_unmatched BOOLEAN NOT NULL DEFAULT FALSE,
    retry_at            TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (session_id, group_key)
);

CREATE INDEX IF NOT EXISTS idx_upload_album_groups_session
    ON upload_album_groups (session_id, id ASC);

CREATE TABLE IF NOT EXISTS upload_session_tracks (
    id                  BIGSERIAL PRIMARY KEY,
    session_id          TEXT NOT NULL REFERENCES upload_sessions(id) ON DELETE CASCADE,
    group_key           TEXT NOT NULL DEFAULT '',
    relpath             TEXT NOT NULL,
    src_path            TEXT NOT NULL DEFAULT '',
    dst_path            TEXT NOT NULL DEFAULT '',
    title               TEXT NOT NULL DEFAULT '',
    artist              TEXT NOT NULL DEFAULT '',
    album               TEXT NOT NULL DEFAULT '',
    album_artist        TEXT NOT NULL DEFAULT '',
    disc_number         INTEGER NOT NULL DEFAULT 1,
    track_number        INTEGER NOT NULL DEFAULT 0,
    year                INTEGER NOT NULL DEFAULT 0,
    genres              TEXT NOT NULL DEFAULT '',
    duration_ms         INTEGER NOT NULL DEFAULT 0,
    bitrate_kbps        INTEGER NOT NULL DEFAULT 0,
    bit_depth           INTEGER NOT NULL DEFAULT 0,
    sample_rate         INTEGER NOT NULL DEFAULT 0,
    size_bytes          BIGINT NOT NULL DEFAULT 0,
    mtime_ns            BIGINT NOT NULL DEFAULT 0,
    quality             TEXT NOT NULL DEFAULT '',
    isrc                TEXT NOT NULL DEFAULT '',
    release_mbid        TEXT NOT NULL DEFAULT '',
    recording_mbid      TEXT NOT NULL DEFAULT '',
    release_group_mbid  TEXT NOT NULL DEFAULT '',
    release_track_mbid  TEXT NOT NULL DEFAULT '',
    artist_mbids        TEXT[] NOT NULL DEFAULT '{}',
    album_artist_mbids  TEXT[] NOT NULL DEFAULT '{}',
    fpcalc_hash         TEXT NOT NULL DEFAULT '',
    fpcalc_done         BOOLEAN NOT NULL DEFAULT FALSE,
    acoustid_done       BOOLEAN NOT NULL DEFAULT FALSE,
    match_done          BOOLEAN NOT NULL DEFAULT FALSE,
    acoustid_score      DOUBLE PRECISION NOT NULL DEFAULT 0,
    duplicate_existing  BOOLEAN NOT NULL DEFAULT FALSE,
    import_state        TEXT NOT NULL DEFAULT 'pending'
                        CHECK (import_state IN ('pending', 'tagged', 'moved', 'indexed', 'failed', 'skipped')),
    last_error          TEXT NOT NULL DEFAULT '',
    retry_at            TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (session_id, relpath)
);

CREATE INDEX IF NOT EXISTS idx_upload_session_tracks_session_state
    ON upload_session_tracks (session_id, import_state, disc_number, track_number, relpath);

CREATE INDEX IF NOT EXISTS idx_upload_session_tracks_group
    ON upload_session_tracks (session_id, group_key);
-- Add source origin tracking ("browser" | "inbox") and optional source_path
-- so browser uploads and inbox directory drops render identically in /import.

ALTER TABLE upload_sessions
    ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'browser';

ALTER TABLE upload_sessions
    ADD COLUMN IF NOT EXISTS source_path TEXT NOT NULL DEFAULT '';
-- One-time cleanup of permanently invalid failed wanted rows lacking both release_mbid and release_group_mbid.
-- Valid failed grabs (e.g. "No Match", peer errors, timeouts, MB 503/429) are preserved.

DELETE FROM wanted_items
WHERE status = 'failed'
  AND LOWER(COALESCE(last_error, '')) LIKE '%release_mbid or release_group_mbid required%';
