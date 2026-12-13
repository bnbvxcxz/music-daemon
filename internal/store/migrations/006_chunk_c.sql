-- Persistent upstream provider rate-limit budget, external link cache, user accounts, actor attribution, and folded search index.
CREATE TABLE IF NOT EXISTS metadata_provider_budget (
    provider           TEXT PRIMARY KEY,
    next_request_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    rate_limited_until TIMESTAMPTZ,
    forbidden_until    TIMESTAMPTZ,
    last_status        INT NOT NULL DEFAULT 0,
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS external_link_cache (
    url_hash    TEXT PRIMARY KEY,
    source_url  TEXT NOT NULL,
    kind        TEXT NOT NULL,
    mbid        TEXT NOT NULL,
    title       TEXT NOT NULL DEFAULT '',
    artist_name TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'member' CHECK (role IN ('admin', 'member')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE wanted_items ADD COLUMN IF NOT EXISTS requested_by TEXT NOT NULL DEFAULT '';
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS actor TEXT NOT NULL DEFAULT '';
ALTER TABLE library_tracks ADD COLUMN IF NOT EXISTS search_norm TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_library_tracks_search_norm ON library_tracks (search_norm);
