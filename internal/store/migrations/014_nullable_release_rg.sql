-- Allow unhydrated release stub rows to omit release_group_mbid instead of
-- storing release_mbid as a bogus self-referential release_group_mbid.
ALTER TABLE releases ALTER COLUMN release_group_mbid DROP NOT NULL;

UPDATE releases
SET release_group_mbid = NULL
WHERE release_group_mbid = mbid
  AND track_count = 0
  AND country IS NULL
  AND status IS NULL
  AND format IS NULL;
