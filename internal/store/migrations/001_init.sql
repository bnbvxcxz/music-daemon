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
