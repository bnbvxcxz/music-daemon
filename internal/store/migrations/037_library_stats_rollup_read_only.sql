-- Add read_only_tracks to library_stats_rollup so GetLibraryStatsSummary can read
-- track/read-only/writable counts from the rollup row instead of scanning library_tracks.

ALTER TABLE library_stats_rollup
    ADD COLUMN IF NOT EXISTS read_only_tracks INTEGER NOT NULL DEFAULT 0;

UPDATE library_stats_rollup
SET read_only_tracks = COALESCE((
    SELECT COUNT(*)::int FROM library_tracks WHERE read_only = TRUE
), 0)
WHERE id = 1;
