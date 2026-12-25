-- Allow canceled and skipped statuses on wanted_items for rule-based pruning and acquire skips.
ALTER TABLE wanted_items DROP CONSTRAINT IF EXISTS wanted_items_status_check;
ALTER TABLE wanted_items ADD CONSTRAINT wanted_items_status_check
    CHECK (status IN ('pending', 'searching', 'downloading', 'staged', 'imported', 'failed', 'canceled', 'skipped'));
