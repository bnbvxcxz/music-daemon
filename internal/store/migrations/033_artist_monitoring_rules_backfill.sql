-- One-time backfill of any remaining daemon_state artist_rule:* entries
-- into artist_monitoring_rules and cleanup of legacy daemon_state keys.

INSERT INTO artist_monitoring_rules (
    artist_mbid, mode, scope, primary_types, secondary_types,
    quality_profile, cutoff_tier, max_tier, tier_order, updated_at
)
SELECT
    LOWER(SUBSTRING(ds.key FROM 13))::uuid,
    'custom',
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

DELETE FROM daemon_state
WHERE key LIKE 'artist_rule:%';
