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
