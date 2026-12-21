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
