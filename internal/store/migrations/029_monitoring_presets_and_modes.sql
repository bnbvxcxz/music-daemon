-- Add reusable monitoring_presets table and explicit mode/preset_id columns on artist_monitoring_rules.

CREATE TABLE IF NOT EXISTS monitoring_presets (
    id              BIGSERIAL PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,
    scope           TEXT NOT NULL DEFAULT 'selected',
    primary_types   TEXT[] NOT NULL DEFAULT ARRAY['Album', 'EP'],
    secondary_types TEXT[] NOT NULL DEFAULT '{}',
    quality_profile TEXT NOT NULL DEFAULT 'lossless_preferred',
    cutoff_tier     TEXT NOT NULL DEFAULT 'flac-standard',
    max_tier        TEXT NOT NULL DEFAULT '',
    tier_order      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO monitoring_presets (name, scope, primary_types, secondary_types, quality_profile, cutoff_tier)
VALUES
    ('Album Only', 'selected', ARRAY['Album'], '{}', 'lossless_preferred', 'flac-standard'),
    ('Album + EP', 'selected', ARRAY['Album', 'EP'], '{}', 'lossless_preferred', 'flac-standard'),
    ('Album + EP + Single', 'selected', ARRAY['Album', 'EP', 'Single'], '{}', 'lossless_preferred', 'flac-standard')
ON CONFLICT (name) DO NOTHING;

ALTER TABLE artist_monitoring_rules
    ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'custom'
        CHECK (mode IN ('default', 'preset', 'custom')),
    ADD COLUMN IF NOT EXISTS preset_id BIGINT REFERENCES monitoring_presets(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_artist_monitoring_rules_preset_id
    ON artist_monitoring_rules (preset_id)
    WHERE preset_id IS NOT NULL;
