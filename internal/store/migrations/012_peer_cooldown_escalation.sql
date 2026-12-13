ALTER TABLE slskd_peer_reputation
    ADD COLUMN IF NOT EXISTS cooldown_step INTEGER NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_slskd_peer_reputation_cooldown
    ON slskd_peer_reputation (cooldown_until)
    WHERE cooldown_until IS NOT NULL;
