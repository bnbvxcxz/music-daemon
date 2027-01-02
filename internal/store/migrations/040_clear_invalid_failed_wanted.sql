-- One-time cleanup of permanently invalid failed wanted rows lacking both release_mbid and release_group_mbid.
-- Valid failed grabs (e.g. "No Match", peer errors, timeouts, MB 503/429) are preserved.

DELETE FROM wanted_items
WHERE status = 'failed'
  AND LOWER(COALESCE(last_error, '')) LIKE '%release_mbid or release_group_mbid required%';
