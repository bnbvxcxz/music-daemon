package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

func (r *pgArtistRepo) ListCalendarReleaseGroups(ctx context.Context, primaryType string) ([]CalendarRow, error) {
	if r.db == nil {
		return nil, nil
	}
	pt := strings.TrimSpace(primaryType)
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(a.mbid::text, ''), COALESCE(a.name, ''), rg.mbid::text, rg.title,
		       COALESCE(rg.primary_type, ''), COALESCE(rg.first_release_date, ''),
		       EXISTS (
		           SELECT 1 FROM releases rel
		           JOIN library_tracks lt ON lt.release_mbid = rel.mbid
		           WHERE rel.release_group_mbid = rg.mbid
		       ) AS owned
		FROM release_groups rg
		JOIN artists a ON a.mbid = rg.artist_mbid
		WHERE a.monitored = TRUE
		  AND COALESCE(rg.first_release_date, '') <> ''
		  AND ($1 = '' OR LOWER(COALESCE(rg.primary_type, '')) = LOWER($1))
		ORDER BY rg.first_release_date DESC
		LIMIT 200`, pt)
	if err != nil {
		return nil, fmt.Errorf("list calendar release groups: %w", err)
	}
	defer rows.Close()
	var out []CalendarRow
	for rows.Next() {
		var row CalendarRow
		if err := rows.Scan(&row.ArtistMBID, &row.ArtistName, &row.ReleaseGroupMBID, &row.Title, &row.PrimaryType, &row.FirstReleaseDate, &row.Owned); err != nil {
			return nil, fmt.Errorf("scan calendar release: %w", err)
		}
		row.ArtistMBID = domain.NormalizeMBID(row.ArtistMBID)
		row.ReleaseGroupMBID = domain.NormalizeMBID(row.ReleaseGroupMBID)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate calendar releases: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) ListMonitoredReleaseGroupsMissingOwned(ctx context.Context) ([]ReleaseGroupRow, error) {
	return r.ListMonitoredReleaseGroupsMissingOwnedPage(ctx, "", 0, 0)
}

func activityRGFilterClause(filter string, argIdx int) (string, []any) {
	f := strings.TrimSpace(strings.ToLower(filter))
	if f == "" {
		return "", nil
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	pat := "%" + esc.Replace(f) + "%"
	return fmt.Sprintf(" AND (LOWER(COALESCE(a.name, '')) LIKE $%d ESCAPE '\\' OR LOWER(rg.title) LIKE $%d ESCAPE '\\')", argIdx, argIdx), []any{pat}
}

func (r *pgArtistRepo) ListMonitoredReleaseGroupsMissingOwnedPage(ctx context.Context, filter string, limit, offset int) ([]ReleaseGroupRow, error) {
	if r.db == nil {
		return nil, nil
	}
	filterSQL, args := activityRGFilterClause(filter, 1)
	limitSQL := ""
	if limit > 0 {
		if offset < 0 {
			offset = 0
		}
		args = append(args, limit, offset)
		limitSQL = fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT rg.mbid::text, COALESCE(rg.artist_mbid::text, ''), COALESCE(a.name, ''), rg.title, COALESCE(rg.primary_type, ''),
		       COALESCE(rg.secondary_types, '{}'), COALESCE(rg.first_release_date, ''), rg.monitored
		FROM release_groups rg
		LEFT JOIN artists a ON a.mbid = rg.artist_mbid
		WHERE rg.monitored = TRUE
		  AND NOT EXISTS (
		      SELECT 1 FROM releases rel
		      JOIN library_tracks lt ON lt.release_mbid = rel.mbid
		      WHERE rel.release_group_mbid = rg.mbid
		  )`+filterSQL+`
		ORDER BY rg.first_release_date DESC NULLS LAST, rg.title ASC`+limitSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("list missing monitored release groups: %w", err)
	}
	defer rows.Close()
	var out []ReleaseGroupRow
	for rows.Next() {
		var rg ReleaseGroupRow
		if err := rows.Scan(&rg.MBID, &rg.ArtistMBID, &rg.ArtistName, &rg.Title, &rg.PrimaryType, pq.Array(&rg.SecondaryTypes), &rg.FirstReleaseDate, &rg.Monitored); err != nil {
			return nil, fmt.Errorf("scan missing release group: %w", err)
		}
		rg.MBID = domain.NormalizeMBID(rg.MBID)
		rg.ArtistMBID = domain.NormalizeMBID(rg.ArtistMBID)
		out = append(out, rg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate missing release groups: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) ListMonitoredReleaseGroupsPartialPage(ctx context.Context, filter string, limit, offset int) ([]ReleaseGroupWithCounts, error) {
	if r.db == nil {
		return nil, nil
	}
	filterSQL, args := activityRGFilterClause(filter, 1)
	limitSQL := ""
	if limit > 0 {
		if offset < 0 {
			offset = 0
		}
		args = append(args, limit, offset)
		limitSQL = fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT rg.mbid::text, COALESCE(rg.artist_mbid::text, ''), COALESCE(a.name, ''), rg.title,
		       COALESCE(rg.primary_type, ''), COALESCE(rg.secondary_types, '{}'), COALESCE(rg.first_release_date, ''),
		       COALESCE(ed.mbid::text, ''), COALESCE(ed.track_count, 0),
		       COALESCE(ed.owned_count, 0)
		FROM release_groups rg
		LEFT JOIN artists a ON a.mbid = rg.artist_mbid
		LEFT JOIN LATERAL (
			SELECT rel.mbid, rel.track_count, COUNT(lt.id) AS owned_count
			FROM releases rel
			LEFT JOIN library_tracks lt ON lt.release_mbid = rel.mbid
			WHERE rel.release_group_mbid = rg.mbid
			GROUP BY rel.mbid, rel.track_count
			HAVING COALESCE(rel.track_count, 0) > 0 AND COUNT(lt.id) > 0 AND COUNT(lt.id) < COALESCE(rel.track_count, 0)
			ORDER BY COUNT(lt.id) DESC, rel.track_count DESC, rel.mbid ASC
			LIMIT 1
		) ed ON TRUE
		WHERE rg.monitored = TRUE`+filterSQL+`
		  AND ed.mbid IS NOT NULL
		ORDER BY rg.title ASC`+limitSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("list partial monitored release groups: %w", err)
	}
	defer rows.Close()
	return scanReleaseGroupWithCounts(rows)
}

func (r *pgArtistRepo) CountActivityMissingItems(ctx context.Context, filter string) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	filterSQL, args := activityRGFilterClause(filter, 1)
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		WITH missing_rgs AS (
			SELECT rg.mbid
			FROM release_groups rg
			LEFT JOIN artists a ON a.mbid = rg.artist_mbid
			WHERE rg.monitored = TRUE
			  AND NOT EXISTS (
			      SELECT 1 FROM releases rel
			      JOIN library_tracks lt ON lt.release_mbid = rel.mbid
			      WHERE rel.release_group_mbid = rg.mbid
			  )`+filterSQL+`
		),
		partial_rgs AS (
			SELECT rg.mbid
			FROM release_groups rg
			LEFT JOIN artists a ON a.mbid = rg.artist_mbid
			LEFT JOIN releases rel ON rel.release_group_mbid = rg.mbid
			LEFT JOIN library_tracks lt ON lt.release_mbid = rel.mbid
			WHERE rg.monitored = TRUE`+filterSQL+`
			GROUP BY rg.mbid, rel.mbid, rel.track_count
			HAVING COALESCE(rel.track_count, 0) > 0 AND COUNT(lt.id) > 0 AND COUNT(lt.id) < COALESCE(rel.track_count, 0)
		)
		SELECT COUNT(*) FROM (
			SELECT mbid FROM missing_rgs
			UNION
			SELECT mbid FROM partial_rgs
		) u`, args...).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count activity missing items: %w", err)
	}
	return cnt, nil
}

func (r *pgArtistRepo) ListMonitoredReleaseGroupsWithCounts(ctx context.Context) ([]ReleaseGroupWithCounts, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT rg.mbid::text, COALESCE(rg.artist_mbid::text, ''), COALESCE(a.name, ''), rg.title,
		       COALESCE(rg.primary_type, ''), COALESCE(rg.secondary_types, '{}'), COALESCE(rg.first_release_date, ''),
		       COALESCE(rel.mbid::text, ''), COALESCE(rel.track_count, 0),
		       COUNT(lt.id) AS owned_count
		FROM release_groups rg
		LEFT JOIN artists a ON a.mbid = rg.artist_mbid
		LEFT JOIN releases rel ON rel.release_group_mbid = rg.mbid
		LEFT JOIN library_tracks lt ON lt.release_mbid = rel.mbid
		WHERE rg.monitored = TRUE
		GROUP BY rg.mbid, rg.artist_mbid, a.name, rg.title, rg.primary_type, rg.secondary_types, rg.first_release_date, rel.mbid, rel.track_count
		ORDER BY rg.title ASC`)
	if err != nil {
		return nil, fmt.Errorf("list monitored release groups with counts: %w", err)
	}
	defer rows.Close()
	return scanReleaseGroupWithCounts(rows)
}

func scanReleaseGroupWithCounts(rows *sql.Rows) ([]ReleaseGroupWithCounts, error) {
	var out []ReleaseGroupWithCounts
	for rows.Next() {
		var item ReleaseGroupWithCounts
		if err := rows.Scan(&item.ReleaseGroupMBID, &item.ArtistMBID, &item.ArtistName, &item.Title, &item.PrimaryType, pq.Array(&item.SecondaryTypes), &item.FirstReleaseDate, &item.ReleaseMBID, &item.ExpectedTracks, &item.OwnedTracks); err != nil {
			return nil, fmt.Errorf("scan monitored release group counts: %w", err)
		}
		item.ReleaseGroupMBID = domain.NormalizeMBID(item.ReleaseGroupMBID)
		item.ArtistMBID = domain.NormalizeMBID(item.ArtistMBID)
		item.ReleaseMBID = domain.NormalizeMBID(item.ReleaseMBID)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate monitored release group counts: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) ListLibraryArtistMBIDsNeedingSync(ctx context.Context, ttl time.Duration, limit int) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	cutoff := time.Now().UTC().Add(-ttl)
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT a.mbid
		FROM (
			SELECT artist_mbid::text AS mbid FROM library_tracks WHERE artist_mbid IS NOT NULL
			UNION
			SELECT artist_mbid AS mbid FROM library_track_meta WHERE artist_mbid <> ''
			UNION
			SELECT album_artist_mbid AS mbid FROM library_track_meta WHERE album_artist_mbid <> ''
		) a
		WHERE NOT EXISTS (
			SELECT 1 FROM mb_entity_cache c
			WHERE c.kind = 'artist' AND c.mbid = a.mbid AND c.cached_at > $1
		)
		LIMIT $2`, cutoff, limit)
	if err != nil {
		return nil, fmt.Errorf("list library artist mbids needing sync: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var mbid string
		if sErr := rows.Scan(&mbid); sErr == nil {
			if norm := domain.NormalizeMBID(mbid); norm != "" {
				out = append(out, norm)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate library artist mbids needing sync: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) GetRelease(ctx context.Context, releaseMBID string) (ReleaseRow, bool, error) {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return ReleaseRow{}, false, nil
	}
	var rel ReleaseRow
	err := r.db.QueryRowContext(ctx, `
		SELECT mbid::text, COALESCE(release_group_mbid::text, ''), title, artist_credit,
		       COALESCE(country, ''), COALESCE(status, ''), COALESCE(format, ''),
		       COALESCE(release_date, ''), COALESCE(catalog_number, ''), COALESCE(label, ''),
		       COALESCE(pseudo_release_mbid::text, ''), track_count
		FROM releases
		WHERE mbid = $1::uuid`, domain.NormalizeMBID(releaseMBID)).
		Scan(&rel.MBID, &rel.ReleaseGroupMBID, &rel.Title, &rel.ArtistCredit,
			&rel.Country, &rel.Status, &rel.Format, &rel.ReleaseDate,
			&rel.CatalogNumber, &rel.Label, &rel.PseudoReleaseMBID, &rel.TrackCount)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleaseRow{}, false, nil
	}
	if err != nil {
		return ReleaseRow{}, false, fmt.Errorf("get release: %w", err)
	}
	rel.MBID = domain.NormalizeMBID(rel.MBID)
	rel.ReleaseGroupMBID = domain.NormalizeMBID(rel.ReleaseGroupMBID)
	rel.PseudoReleaseMBID = domain.NormalizeMBID(rel.PseudoReleaseMBID)
	return rel, true, nil
}

func (r *pgArtistRepo) ListEditionsByReleaseGroup(ctx context.Context, rgMBID string) ([]ReleaseRow, error) {
	if r.db == nil || !domain.IsValidMBID(rgMBID) {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid::text, COALESCE(release_group_mbid::text, ''), title, artist_credit,
		       COALESCE(country, ''), COALESCE(status, ''), COALESCE(format, ''),
		       COALESCE(release_date, ''), COALESCE(catalog_number, ''), COALESCE(label, ''),
		       COALESCE(pseudo_release_mbid::text, ''), track_count
		FROM releases
		WHERE release_group_mbid = $1::uuid
		ORDER BY release_date ASC NULLS LAST, title ASC`, domain.NormalizeMBID(rgMBID))
	if err != nil {
		return nil, fmt.Errorf("list editions by release group: %w", err)
	}
	defer rows.Close()
	return scanReleaseRows(rows)
}

func (r *pgArtistRepo) ListReleasesByMBIDs(ctx context.Context, mbids []string) ([]ReleaseRow, error) {
	if r.db == nil || len(mbids) == 0 {
		return nil, nil
	}
	clean := normalizeValidMBIDs(mbids)
	if len(clean) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid::text, COALESCE(release_group_mbid::text, ''), title, artist_credit,
		       COALESCE(country, ''), COALESCE(status, ''), COALESCE(format, ''),
		       COALESCE(release_date, ''), COALESCE(catalog_number, ''), COALESCE(label, ''),
		       COALESCE(pseudo_release_mbid::text, ''), track_count
		FROM releases
		WHERE mbid = ANY($1::uuid[])`, pq.Array(clean))
	if err != nil {
		return nil, fmt.Errorf("list releases by mbids: %w", err)
	}
	defer rows.Close()
	return scanReleaseRows(rows)
}

func (r *pgArtistRepo) ListReleaseToRGMap(ctx context.Context) (map[string]string, error) {
	out := make(map[string]string)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT mbid::text, COALESCE(release_group_mbid::text, '') FROM releases WHERE release_group_mbid IS NOT NULL AND release_group_mbid <> mbid`)
	if err != nil {
		return out, fmt.Errorf("list release to rg map: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rmbid, rgmbid string
		if rows.Scan(&rmbid, &rgmbid) == nil && rgmbid != "" {
			out[domain.NormalizeMBID(rmbid)] = domain.NormalizeMBID(rgmbid)
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("iterate release to rg map: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) ListRGOwnedAndTotalCounts(ctx context.Context) (map[string]int, map[string]int, error) {
	owned := make(map[string]int)
	total := make(map[string]int)
	if r.db == nil {
		return owned, total, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.release_group_mbid::text, COUNT(lt.id), COALESCE(MAX(r.track_count), 0)
		FROM releases r
		LEFT JOIN library_tracks lt ON lt.release_mbid = r.mbid
		WHERE r.release_group_mbid IS NOT NULL
		  AND r.release_group_mbid <> r.mbid
		GROUP BY r.release_group_mbid`)
	if err != nil {
		return owned, total, fmt.Errorf("query rg total counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rgID string
		var o, t int
		if rows.Scan(&rgID, &o, &t) == nil {
			owned[rgID] = o
			total[rgID] = t
		}
	}
	if err := rows.Err(); err != nil {
		return owned, total, fmt.Errorf("iterate rg counts: %w", err)
	}
	return owned, total, nil
}

func (r *pgArtistRepo) ListRGOwnedAndTotalCountsForRGs(ctx context.Context, rgMBIDs []string) (map[string]int, map[string]int, error) {
	owned := make(map[string]int)
	total := make(map[string]int)
	if r.db == nil {
		return owned, total, nil
	}
	clean := normalizeValidMBIDs(rgMBIDs)
	if len(clean) == 0 {
		return owned, total, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT r.release_group_mbid::text, COUNT(lt.id), COALESCE(MAX(r.track_count), 0)
		FROM releases r
		LEFT JOIN library_tracks lt ON lt.release_mbid = r.mbid
		WHERE r.release_group_mbid = ANY($1::uuid[])
		GROUP BY r.release_group_mbid`, pq.Array(clean))
	if err != nil {
		return owned, total, fmt.Errorf("query scoped rg total counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rgID string
		var o, t int
		if rows.Scan(&rgID, &o, &t) == nil && rgID != "" {
			owned[domain.NormalizeMBID(rgID)] = o
			total[domain.NormalizeMBID(rgID)] = t
		}
	}
	if err := rows.Err(); err != nil {
		return owned, total, fmt.Errorf("iterate scoped rg counts: %w", err)
	}
	return owned, total, nil
}

func (r *pgArtistRepo) CountCatalogEntities(ctx context.Context) (int, int, int, error) {
	if r.db == nil {
		return 0, 0, 0, nil
	}
	var a, rg, rel int
	err := r.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM artists),
		       (SELECT COUNT(*) FROM release_groups),
		       (SELECT COUNT(*) FROM releases)`).Scan(&a, &rg, &rel)
	if err != nil {
		return a, rg, rel, fmt.Errorf("CountCatalogEntities: %w", err)
	}
	return a, rg, rel, nil
}

func scanReleaseRows(rows *sql.Rows) ([]ReleaseRow, error) {
	var out []ReleaseRow
	for rows.Next() {
		var rel ReleaseRow
		if err := rows.Scan(&rel.MBID, &rel.ReleaseGroupMBID, &rel.Title, &rel.ArtistCredit,
			&rel.Country, &rel.Status, &rel.Format, &rel.ReleaseDate,
			&rel.CatalogNumber, &rel.Label, &rel.PseudoReleaseMBID, &rel.TrackCount); err != nil {
			return nil, fmt.Errorf("scan release row: %w", err)
		}
		rel.MBID = domain.NormalizeMBID(rel.MBID)
		rel.ReleaseGroupMBID = domain.NormalizeMBID(rel.ReleaseGroupMBID)
		rel.PseudoReleaseMBID = domain.NormalizeMBID(rel.PseudoReleaseMBID)
		out = append(out, rel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate release rows: %w", err)
	}
	return out, nil
}

func normalizeValidMBIDs(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		n := domain.NormalizeMBID(raw)
		if domain.IsValidMBID(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (r *pgArtistRepo) GetReleaseWithTrackCount(ctx context.Context, mbid string) (string, int, bool, error) {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return "", 0, false, nil
	}
	var title string
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT title, track_count
		FROM releases
		WHERE mbid = $1::uuid`, domain.NormalizeMBID(mbid)).Scan(&title, &cnt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("get release track count: %w", err)
	}
	return title, cnt, true, nil
}
