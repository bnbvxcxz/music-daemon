-- Drop unused users table, promote artist_rule:* to artist_monitoring_rules,
-- add track_lyrics_meta for tiered ELRC upgrade tracking, and add indexed cover/probe
-- health columns on library_track_meta.

DROP TABLE IF EXISTS users;

CREATE TABLE IF NOT EXISTS artist_monitoring_rules (
    artist_mbid     UUID PRIMARY KEY,
    scope           TEXT NOT NULL DEFAULT 'selected',
    primary_types   TEXT[] NOT NULL DEFAULT ARRAY['Album', 'EP'],
    secondary_types TEXT[] NOT NULL DEFAULT '{}',
    quality_profile TEXT NOT NULL DEFAULT 'lossless_preferred',
    cutoff_tier     TEXT NOT NULL DEFAULT 'flac-standard',
    max_tier        TEXT NOT NULL DEFAULT '',
    tier_order      TEXT NOT NULL DEFAULT '',
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO artist_monitoring_rules (
    artist_mbid, scope, primary_types, secondary_types,
    quality_profile, cutoff_tier, max_tier, tier_order, updated_at
)
SELECT
    LOWER(SUBSTRING(ds.key FROM 13))::uuid,
    COALESCE(NULLIF(ds.value::jsonb->>'scope', ''), 'selected'),
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'primary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'primary_types'))
        ELSE '{}'::text[]
    END,
    CASE
        WHEN jsonb_typeof(ds.value::jsonb->'secondary_types') = 'array'
        THEN ARRAY(SELECT jsonb_array_elements_text(ds.value::jsonb->'secondary_types'))
        ELSE '{}'::text[]
    END,
    COALESCE(NULLIF(ds.value::jsonb->>'quality_profile', ''), 'lossless_preferred'),
    COALESCE(NULLIF(ds.value::jsonb->>'cutoff_tier', ''), 'flac-standard'),
    COALESCE(ds.value::jsonb->>'max_tier', ''),
    COALESCE(ds.value::jsonb->>'tier_order', ''),
    ds.updated_at
FROM daemon_state ds
WHERE ds.key ~ '^artist_rule:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
  AND jsonb_typeof(ds.value::jsonb) = 'object'
ON CONFLICT (artist_mbid) DO NOTHING;

CREATE TABLE IF NOT EXISTS track_lyrics_meta (
    path                    TEXT PRIMARY KEY,
    lyric_tier              TEXT NOT NULL DEFAULT 'none'
                            CHECK (lyric_tier IN ('none', 'plain', 'synced', 'enhanced')),
    provider                TEXT NOT NULL DEFAULT '',
    last_upgrade_attempt_at TIMESTAMPTZ,
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_track_lyrics_meta_upgrade
    ON track_lyrics_meta (lyric_tier, last_upgrade_attempt_at);

ALTER TABLE library_track_meta
    ADD COLUMN IF NOT EXISTS has_cover        BOOLEAN,
    ADD COLUMN IF NOT EXISTS cover_checked_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS probe_status     TEXT NOT NULL DEFAULT ''
                             CHECK (probe_status IN ('', 'ok', 'corrupt', 'unreadable')),
    ADD COLUMN IF NOT EXISTS probe_checked_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_library_track_meta_missing_cover
    ON library_track_meta (path)
    WHERE has_cover = FALSE;

CREATE INDEX IF NOT EXISTS idx_library_track_meta_probe_status
    ON library_track_meta (probe_status)
    WHERE probe_status IN ('corrupt', 'unreadable');
