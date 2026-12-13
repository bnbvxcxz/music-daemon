-- Add per-track cutoff upgrade lock (ignore_cutoff) on library_tracks.
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS ignore_cutoff BOOLEAN NOT NULL DEFAULT FALSE;
