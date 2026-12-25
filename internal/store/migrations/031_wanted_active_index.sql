-- Recreate partial active/failed wanted index to match WantedActiveStatuses (pending, searching, downloading, staged) + failed.
DROP INDEX IF EXISTS idx_wanted_items_active_updated;
CREATE INDEX IF NOT EXISTS idx_wanted_items_active_updated
    ON wanted_items (updated_at DESC, id DESC)
    WHERE status IN ('pending', 'searching', 'downloading', 'staged', 'failed');
