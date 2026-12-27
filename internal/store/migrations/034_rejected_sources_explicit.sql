-- Additive migration 034: distinguish explicit user rejections from automatic failures in rejected_sources.

ALTER TABLE rejected_sources
    ADD COLUMN IF NOT EXISTS explicit BOOLEAN NOT NULL DEFAULT FALSE;
