-- Clean dangling artist_monitoring_rules rows and enforce ON DELETE CASCADE FK to artists(mbid).
DELETE FROM artist_monitoring_rules
WHERE artist_mbid NOT IN (SELECT mbid FROM artists);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'fk_artist_monitoring_rules_artist'
          AND conrelid = 'artist_monitoring_rules'::regclass
    ) THEN
        ALTER TABLE artist_monitoring_rules
            ADD CONSTRAINT fk_artist_monitoring_rules_artist
            FOREIGN KEY (artist_mbid) REFERENCES artists(mbid) ON DELETE CASCADE;
    END IF;
END $$;
