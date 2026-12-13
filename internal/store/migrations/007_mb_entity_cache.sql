-- Smart persistent MusicBrainz entity cache + typed release_group support on wanted_items.
CREATE TABLE IF NOT EXISTS mb_entity_cache (
    kind             TEXT NOT NULL,
    mbid             TEXT NOT NULL,
    payload_json     TEXT NOT NULL,
    cached_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_accessed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    hit_count        INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (kind, mbid)
);

CREATE INDEX IF NOT EXISTS idx_mb_entity_cache_prune
    ON mb_entity_cache (cached_at, hit_count);

ALTER TABLE wanted_items DROP CONSTRAINT IF EXISTS wanted_items_kind_check;
ALTER TABLE wanted_items ADD CONSTRAINT wanted_items_kind_check
    CHECK (kind IN ('release', 'release_group', 'recording'));
ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS release_group_mbid UUID NULL;
CREATE INDEX IF NOT EXISTS idx_wanted_items_rg_mbid
    ON wanted_items (release_group_mbid)
    WHERE release_group_mbid IS NOT NULL;
