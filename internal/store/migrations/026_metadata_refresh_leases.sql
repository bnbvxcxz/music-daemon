-- Persist distributed leases for metadata refresh jobs so overlapping workers do not stomp each other.
CREATE TABLE IF NOT EXISTS metadata_refresh_leases (
    lease_key  TEXT PRIMARY KEY,
    owner_id   TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_metadata_refresh_leases_expires_at
    ON metadata_refresh_leases (expires_at);
