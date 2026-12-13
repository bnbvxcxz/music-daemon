-- Add per-track MusicBrainz matching opt-out flag (ignore_mb_matching) on library_tracks.
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS ignore_mb_matching BOOLEAN NOT NULL DEFAULT FALSE;
