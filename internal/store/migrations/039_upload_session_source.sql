-- Add source origin tracking ("browser" | "inbox") and optional source_path
-- so browser uploads and inbox directory drops render identically in /import.

ALTER TABLE upload_sessions
    ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'browser';

ALTER TABLE upload_sessions
    ADD COLUMN IF NOT EXISTS source_path TEXT NOT NULL DEFAULT '';
