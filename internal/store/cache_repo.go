package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// EntityCacheKind identifies the typed payload schema stored in mb_entity_cache.
type EntityCacheKind string

const (
	// EntityCacheKindArtist stores web ArtistDetailView payloads.
	EntityCacheKindArtist EntityCacheKind = "artist"
	// EntityCacheKindArtistRGs stores worker cached artist release-group lists.
	EntityCacheKindArtistRGs EntityCacheKind = "artist_rgs"
	// EntityCacheKindReleaseGroup stores release-group edition lists ([]domain.Release).
	EntityCacheKindReleaseGroup EntityCacheKind = "release_group"
	// EntityCacheKindRelease stores detailed release payloads with editions and checked timestamp.
	EntityCacheKindRelease EntityCacheKind = "release"
	// EntityCacheKindCAAMissing stores negative Cover Art Archive lookups with a TTL.
	EntityCacheKindCAAMissing EntityCacheKind = "caa_missing"
	// EntityCacheKindISRC stores MusicBrainz /ws/2/isrc lookup results (including negative hits).
	EntityCacheKindISRC EntityCacheKind = "isrc"
)

// AllEntityCacheKinds returns every defined EntityCacheKind value.
func AllEntityCacheKinds() []EntityCacheKind {
	return []EntityCacheKind{
		EntityCacheKindArtist,
		EntityCacheKindArtistRGs,
		EntityCacheKindReleaseGroup,
		EntityCacheKindRelease,
		EntityCacheKindCAAMissing,
		EntityCacheKindISRC,
	}
}

// EntityCacheEntry stores a persisted MusicBrainz payload and hit/freshness metadata.
type EntityCacheEntry struct {
	Kind           EntityCacheKind
	MBID           string
	PayloadJSON    string
	CachedAt       time.Time
	LastAccessedAt time.Time
	HitCount       int
	Stale          bool
}

// EntityCacheRepo manages typed mb_entity_cache entries.
type EntityCacheRepo interface {
	Get(ctx context.Context, kind EntityCacheKind, mbid string, maxAge time.Duration) (EntityCacheEntry, bool, error)
	GetBatch(ctx context.Context, kind EntityCacheKind, mbids []string, maxAge time.Duration) (map[string]EntityCacheEntry, error)
	Put(ctx context.Context, kind EntityCacheKind, mbid, payloadJSON string) error
	Prune(ctx context.Context, cutoffs map[EntityCacheKind]time.Duration, lowFreqAge time.Duration) (int64, error)
}

type pgEntityCacheRepo struct{ db dbConn }

func (r *pgEntityCacheRepo) Get(ctx context.Context, kind EntityCacheKind, mbid string, maxAge time.Duration) (EntityCacheEntry, bool, error) {
	if r == nil || r.db == nil {
		return EntityCacheEntry{}, false, nil
	}
	k := strings.ToLower(strings.TrimSpace(string(kind)))
	id := strings.ToLower(strings.TrimSpace(mbid))
	if k == "" || id == "" {
		return EntityCacheEntry{}, false, nil
	}
	var out EntityCacheEntry
	out.Kind = EntityCacheKind(k)
	out.MBID = id
	err := r.db.QueryRowContext(ctx, `
		SELECT payload_json, cached_at, last_accessed_at, hit_count
		FROM mb_entity_cache
		WHERE kind = $1 AND mbid = $2`,
		k, id,
	).Scan(&out.PayloadJSON, &out.CachedAt, &out.LastAccessedAt, &out.HitCount)
	if errors.Is(err, sql.ErrNoRows) {
		return EntityCacheEntry{}, false, nil
	}
	if err != nil {
		return EntityCacheEntry{}, false, fmt.Errorf("mb_entity_cache get %s/%s: %w", k, id, err)
	}
	if time.Since(out.LastAccessedAt) >= time.Hour {
		_, _ = r.db.ExecContext(ctx, `
			UPDATE mb_entity_cache
			SET hit_count = hit_count + 1, last_accessed_at = NOW()
			WHERE kind = $1 AND mbid = $2 AND last_accessed_at < NOW() - INTERVAL '1 hour'`,
			k, id,
		)
	}
	if maxAge > 0 && time.Since(out.CachedAt) > maxAge {
		out.Stale = true
	}
	return out, true, nil
}

func (r *pgEntityCacheRepo) GetBatch(ctx context.Context, kind EntityCacheKind, mbids []string, maxAge time.Duration) (map[string]EntityCacheEntry, error) {
	out := make(map[string]EntityCacheEntry)
	if r == nil || r.db == nil || len(mbids) == 0 {
		return out, nil
	}
	k := strings.ToLower(strings.TrimSpace(string(kind)))
	if k == "" {
		return out, nil
	}
	clean := make([]string, 0, len(mbids))
	seen := make(map[string]bool, len(mbids))
	for _, id := range mbids {
		norm := strings.ToLower(strings.TrimSpace(id))
		if norm != "" && !seen[norm] {
			seen[norm] = true
			clean = append(clean, norm)
		}
	}
	if len(clean) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid, payload_json, cached_at, last_accessed_at, hit_count
		FROM mb_entity_cache
		WHERE kind = $1 AND mbid = ANY($2)`,
		k, pq.Array(clean),
	)
	if err != nil {
		return out, fmt.Errorf("mb_entity_cache get batch %s: %w", k, err)
	}
	defer rows.Close()
	for rows.Next() {
		var ent EntityCacheEntry
		ent.Kind = EntityCacheKind(k)
		if err := rows.Scan(&ent.MBID, &ent.PayloadJSON, &ent.CachedAt, &ent.LastAccessedAt, &ent.HitCount); err != nil {
			return out, fmt.Errorf("mb_entity_cache scan batch %s: %w", k, err)
		}
		if maxAge > 0 && time.Since(ent.CachedAt) > maxAge {
			ent.Stale = true
		}
		out[ent.MBID] = ent
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("mb_entity_cache iter batch %s: %w", k, err)
	}
	return out, nil
}

func (r *pgEntityCacheRepo) Put(ctx context.Context, kind EntityCacheKind, mbid, payloadJSON string) error {
	if r == nil || r.db == nil {
		return nil
	}
	k := strings.ToLower(strings.TrimSpace(string(kind)))
	id := strings.ToLower(strings.TrimSpace(mbid))
	if k == "" || id == "" || strings.TrimSpace(payloadJSON) == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO mb_entity_cache (kind, mbid, payload_json, cached_at, last_accessed_at, hit_count)
		VALUES ($1, $2, $3, NOW(), NOW(), 1)
		ON CONFLICT (kind, mbid) DO UPDATE SET
			payload_json = EXCLUDED.payload_json,
			cached_at = NOW(),
			last_accessed_at = NOW(),
			hit_count = mb_entity_cache.hit_count + 1`,
		k, id, payloadJSON,
	)
	if err != nil {
		return fmt.Errorf("mb_entity_cache put %s/%s: %w", k, id, err)
	}
	return nil
}

func (r *pgEntityCacheRepo) Prune(ctx context.Context, cutoffs map[EntityCacheKind]time.Duration, lowFreqAge time.Duration) (int64, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	var deleted int64
	now := time.Now().UTC()
	for k, maxAge := range cutoffs {
		if maxAge <= 0 {
			continue
		}
		res, err := r.db.ExecContext(ctx, `
			DELETE FROM mb_entity_cache
			WHERE kind = $1 AND cached_at < $2`,
			strings.ToLower(strings.TrimSpace(string(k))), now.Add(-maxAge),
		)
		if err != nil {
			return deleted, fmt.Errorf("mb_entity_cache prune %s: %w", k, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	if lowFreqAge > 0 {
		res, err := r.db.ExecContext(ctx, `
			DELETE FROM mb_entity_cache
			WHERE hit_count <= 1 AND last_accessed_at < $1`,
			now.Add(-lowFreqAge),
		)
		if err != nil {
			return deleted, fmt.Errorf("mb_entity_cache prune low-freq: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			deleted += n
		}
	}
	const maxEntityCacheRows = 10000
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM mb_entity_cache
		WHERE (kind, mbid) IN (
			SELECT kind, mbid FROM mb_entity_cache
			ORDER BY last_accessed_at DESC
			OFFSET $1
		)`, maxEntityCacheRows)
	if err != nil {
		return deleted, fmt.Errorf("mb_entity_cache prune row-cap: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		deleted += n
	}
	return deleted, nil
}

// GetEntityCacheJSON fetches and unmarshals a cached MusicBrainz entity if present.
func GetEntityCacheJSON(ctx context.Context, st *Store, kind EntityCacheKind, mbid string, maxAge time.Duration, dst any) (found bool, stale bool) {
	if st == nil || !st.HasDB() {
		return false, false
	}
	ent, ok, err := st.EntityCache().Get(ctx, kind, mbid, maxAge)
	if err != nil || !ok || ent.PayloadJSON == "" {
		return false, false
	}
	if uErr := json.Unmarshal([]byte(ent.PayloadJSON), dst); uErr != nil {
		return false, false
	}
	return true, ent.Stale
}

// PutEntityCacheJSON marshals and persists a MusicBrainz entity payload in mb_entity_cache.
func PutEntityCacheJSON(ctx context.Context, st *Store, kind EntityCacheKind, mbid string, val any) error {
	if st == nil || !st.HasDB() {
		return nil
	}
	raw, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("marshal entity cache %s/%s: %w", kind, mbid, err)
	}
	return st.EntityCache().Put(ctx, kind, mbid, string(raw))
}
