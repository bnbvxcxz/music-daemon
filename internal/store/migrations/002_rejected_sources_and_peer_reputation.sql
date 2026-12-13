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
