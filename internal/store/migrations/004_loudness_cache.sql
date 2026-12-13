-- Stat-keyed loudness cache for ReplayGain measurements.
CREATE TABLE IF NOT EXISTS loudness_cache (
    path       TEXT PRIMARY KEY,
    size_bytes BIGINT NOT NULL,
    mtime_ns   BIGINT NOT NULL,
    gain_db    TEXT NOT NULL,
    peak       TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
