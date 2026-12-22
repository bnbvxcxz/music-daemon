-- Track consecutive 503 responses on metadata_provider_budget for jittered exponential backoff.
ALTER TABLE metadata_provider_budget
    ADD COLUMN IF NOT EXISTS consec_503 INT NOT NULL DEFAULT 0;
