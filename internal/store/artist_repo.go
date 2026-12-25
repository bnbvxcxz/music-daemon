package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

// ArtistRow represents a row in the artists table.
type ArtistRow struct {
	MBID          string
	Name          string
	Monitored     bool
	LastCheckedAt *time.Time
}

// ReleaseGroupRow represents a row in the release_groups table.
type ReleaseGroupRow struct {
	MBID             string
	ArtistMBID       string
	ArtistName       string
	Title            string
	PrimaryType      string
	SecondaryTypes   []string
	FirstReleaseDate string
	Monitored        bool
}

// ReleaseRow represents a row in the releases table.
type ReleaseRow struct {
	MBID              string
	ReleaseGroupMBID  string
	Title             string
	ArtistCredit      string
	Country           string
	Status            string
	Format            string
	ReleaseDate       string
	CatalogNumber     string
	Label             string
	PseudoReleaseMBID string
	TrackCount        int
}

// CalendarRow represents a dated release group joined with its artist.
type CalendarRow struct {
	ArtistMBID       string
	ArtistName       string
	ReleaseGroupMBID string
	Title            string
	PrimaryType      string
	FirstReleaseDate string
	Owned            bool
}

// ArtistRepo encapsulates artists, release_groups, and releases SQL operations.
type ArtistRepo interface {
	ListArtists(ctx context.Context, query string) ([]ArtistRow, error)
	ListArtistsByNames(ctx context.Context, names []string) ([]ArtistRow, error)
	ListMonitoredArtists(ctx context.Context) ([]ArtistRow, error)
	GetArtist(ctx context.Context, mbid string) (ArtistRow, bool, error)
	UpsertArtist(ctx context.Context, mbid, name string, monitored bool) error
	SetArtistMonitored(ctx context.Context, mbid string, monitored bool) error
	SetArtistsMonitoredBulk(ctx context.Context, mbids []string, monitored bool) error
	TouchArtistChecked(ctx context.Context, mbid string, at time.Time) error
	DeleteArtist(ctx context.Context, mbid string) error
	ReleaseExists(ctx context.Context, mbid string) (bool, error)
	MonitorReleaseGroupByMBIDOrRelease(ctx context.Context, mbid string) error
	ToggleArtistMonitoredAndCancel(ctx context.Context, mbid string) (bool, error)
	CancelUnstartedForArtist(ctx context.Context, mbid string) error
	GetArtistRule(ctx context.Context, mbid string) (domain.MonitoringRule, bool, error)
	ListArtistRules(ctx context.Context) (map[string]domain.MonitoringRule, error)
	UpsertArtistRule(ctx context.Context, mbid string, rule domain.MonitoringRule) error
	GetArtistRuleAssignment(ctx context.Context, mbid string) (domain.ArtistRuleAssignment, bool, error)
	ListArtistRuleAssignments(ctx context.Context) (map[string]domain.ArtistRuleAssignment, error)
	UpsertArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error
	ListMonitoringPresets(ctx context.Context) ([]domain.MonitoringPreset, error)
	GetMonitoringPreset(ctx context.Context, id int64) (domain.MonitoringPreset, bool, error)
	UpsertMonitoringPreset(ctx context.Context, preset domain.MonitoringPreset) (domain.MonitoringPreset, error)
	DeleteMonitoringPreset(ctx context.Context, id int64) error

	ListReleaseGroupsByArtist(ctx context.Context, artistMBID string) ([]ReleaseGroupRow, error)
	GetReleaseGroup(ctx context.Context, rgMBID string) (ReleaseGroupRow, bool, error)
	UpsertReleaseGroup(ctx context.Context, rg domain.ReleaseGroup, artistMBID string, monitored bool) error
	UpsertNewMonitoredReleaseGroup(ctx context.Context, rg domain.ReleaseGroup) (bool, error)
	SetReleaseGroupMonitored(ctx context.Context, rgMBID string, monitored bool) error
	SetReleaseGroupsMonitoredBulk(ctx context.Context, rgMBIDs []string, monitored bool) error
	ListCalendarReleaseGroups(ctx context.Context, primaryType string) ([]CalendarRow, error)
	ListMonitoredReleaseGroupsMissingOwned(ctx context.Context) ([]ReleaseGroupRow, error)
	ListMonitoredReleaseGroupsMissingOwnedPage(ctx context.Context, filter string, limit, offset int) ([]ReleaseGroupRow, error)
	ListMonitoredReleaseGroupsWithCounts(ctx context.Context) ([]ReleaseGroupWithCounts, error)
	ListMonitoredReleaseGroupsPartialPage(ctx context.Context, filter string, limit, offset int) ([]ReleaseGroupWithCounts, error)
	CountActivityMissingItems(ctx context.Context, filter string) (int, error)
	ListLibraryArtistMBIDsNeedingSync(ctx context.Context, ttl time.Duration, limit int) ([]string, error)

	EnsureRelease(ctx context.Context, releaseMBID, rgMBID, title, artistCredit string) error
	UpsertRelease(ctx context.Context, rel domain.Release, rgMBID string) error
	GetRelease(ctx context.Context, releaseMBID string) (ReleaseRow, bool, error)
	ListEditionsByReleaseGroup(ctx context.Context, rgMBID string) ([]ReleaseRow, error)
	ListReleasesByMBIDs(ctx context.Context, mbids []string) ([]ReleaseRow, error)
	ListReleaseToRGMap(ctx context.Context) (map[string]string, error)
	ListRGOwnedAndTotalCounts(ctx context.Context) (map[string]int, map[string]int, error)
	ListRGOwnedAndTotalCountsForRGs(ctx context.Context, rgMBIDs []string) (map[string]int, map[string]int, error)
	CountCatalogEntities(ctx context.Context) (int, int, int, error)
	GetReleaseWithTrackCount(ctx context.Context, mbid string) (string, int, bool, error)
}

// ReleaseGroupWithCounts holds a monitored release group alongside its expected and owned track counts.
type ReleaseGroupWithCounts struct {
	ReleaseGroupMBID string
	ArtistMBID       string
	ArtistName       string
	Title            string
	PrimaryType      string
	SecondaryTypes   []string
	FirstReleaseDate string
	ReleaseMBID      string
	ExpectedTracks   int
	OwnedTracks      int
}

type pgArtistRepo struct {
	db         *sql.DB
	librarySeq *atomic.Uint64
}

func (r *pgArtistRepo) bumpSeq() {
	if r != nil && r.librarySeq != nil {
		r.librarySeq.Add(1)
	}
}

func (r *pgArtistRepo) ListArtists(ctx context.Context, query string) ([]ArtistRow, error) {
	if r.db == nil {
		return nil, nil
	}
	q := strings.TrimSpace(query)
	var rows *sql.Rows
	var err error
	if q != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q)
		rows, err = r.db.QueryContext(ctx, `
			SELECT mbid::text, name, monitored, last_checked_at
			FROM artists
			WHERE name ILIKE $1 ESCAPE '\'
			ORDER BY LOWER(name) ASC`, "%"+escaped+"%")
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT mbid::text, name, monitored, last_checked_at
			FROM artists
			ORDER BY LOWER(name) ASC`)
	}
	if err != nil {
		return nil, fmt.Errorf("list artists: %w", err)
	}
	defer rows.Close()
	return scanArtistRows(rows)
}

func (r *pgArtistRepo) ListArtistsByNames(ctx context.Context, names []string) ([]ArtistRow, error) {
	if r.db == nil || len(names) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(names))
	lowerNames := make([]string, 0, len(names))
	for _, n := range names {
		ln := strings.ToLower(strings.TrimSpace(n))
		if ln != "" && !seen[ln] {
			seen[ln] = true
			lowerNames = append(lowerNames, ln)
		}
	}
	if len(lowerNames) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid::text, name, monitored, last_checked_at
		FROM artists
		WHERE LOWER(name) = ANY($1)
		ORDER BY LOWER(name) ASC`, pq.Array(lowerNames))
	if err != nil {
		return nil, fmt.Errorf("list artists by names: %w", err)
	}
	defer rows.Close()
	return scanArtistRows(rows)
}

func (r *pgArtistRepo) ListMonitoredArtists(ctx context.Context) ([]ArtistRow, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid::text, name, monitored, last_checked_at
		FROM artists
		WHERE monitored = TRUE
		ORDER BY COALESCE(last_checked_at, '1970-01-01'::timestamptz) ASC, mbid ASC`)
	if err != nil {
		return nil, fmt.Errorf("list monitored artists: %w", err)
	}
	defer rows.Close()
	return scanArtistRows(rows)
}

func scanArtistRows(rows *sql.Rows) ([]ArtistRow, error) {
	var out []ArtistRow
	for rows.Next() {
		var a ArtistRow
		var checked sql.NullTime
		if err := rows.Scan(&a.MBID, &a.Name, &a.Monitored, &checked); err != nil {
			return nil, fmt.Errorf("scan artist: %w", err)
		}
		a.MBID = domain.NormalizeMBID(a.MBID)
		if checked.Valid {
			t := checked.Time
			a.LastCheckedAt = &t
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artists: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) GetArtist(ctx context.Context, mbid string) (ArtistRow, bool, error) {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return ArtistRow{}, false, nil
	}
	var a ArtistRow
	var checked sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT mbid::text, name, monitored, last_checked_at
		FROM artists
		WHERE mbid = $1::uuid`, domain.NormalizeMBID(mbid)).
		Scan(&a.MBID, &a.Name, &a.Monitored, &checked)
	if errors.Is(err, sql.ErrNoRows) {
		return ArtistRow{}, false, nil
	}
	if err != nil {
		return ArtistRow{}, false, fmt.Errorf("get artist: %w", err)
	}
	a.MBID = domain.NormalizeMBID(a.MBID)
	if checked.Valid {
		t := checked.Time
		a.LastCheckedAt = &t
	}
	return a, true, nil
}

func (r *pgArtistRepo) UpsertArtist(ctx context.Context, mbid, name string, monitored bool) error {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO artists (mbid, name, monitored)
		VALUES ($1::uuid, $2, $3)
		ON CONFLICT (mbid) DO UPDATE SET
			name = EXCLUDED.name,
			monitored = EXCLUDED.monitored,
			updated_at = NOW()`,
		domain.NormalizeMBID(mbid), strings.TrimSpace(name), monitored)
	if err != nil {
		return fmt.Errorf("upsert artist: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgArtistRepo) SetArtistMonitored(ctx context.Context, mbid string, monitored bool) error {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return nil
	}
	norm := domain.NormalizeMBID(mbid)
	return withTx(ctx, r.db, "set artist monitored tx", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE artists SET monitored = $2, updated_at = NOW()
			WHERE mbid = $1::uuid`, norm, monitored); err != nil {
			return fmt.Errorf("set artist monitored: %w", err)
		}
		if monitored {
			if _, err := tx.ExecContext(ctx, `
				UPDATE release_groups rg
				SET monitored = TRUE, updated_at = NOW()
				WHERE rg.artist_mbid = $1::uuid
				  AND rg.monitored = FALSE
				  AND NOT EXISTS (
				    SELECT 1 FROM daemon_state ds WHERE ds.key = 'rg_unmonitored:' || rg.mbid::text
				  )`, norm); err != nil {
				return fmt.Errorf("monitor artist release groups: %w", err)
			}
		}
		return nil
	})
}

func (r *pgArtistRepo) SetArtistsMonitoredBulk(ctx context.Context, mbids []string, monitored bool) error {
	if r.db == nil || len(mbids) == 0 {
		return nil
	}
	clean := normalizeValidMBIDs(mbids)
	if len(clean) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE artists SET monitored = $2, updated_at = NOW()
		WHERE mbid = ANY($1::uuid[])`, pq.Array(clean), monitored)
	if err != nil {
		return fmt.Errorf("bulk set artist monitored: %w", err)
	}
	return nil
}

func (r *pgArtistRepo) TouchArtistChecked(ctx context.Context, mbid string, at time.Time) error {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE artists SET last_checked_at = $2, updated_at = NOW()
		WHERE mbid = $1::uuid`, domain.NormalizeMBID(mbid), at)
	if err != nil {
		return fmt.Errorf("update artist last_checked_at: %w", err)
	}
	return nil
}

func (r *pgArtistRepo) DeleteArtist(ctx context.Context, mbid string) error {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM artists WHERE mbid = $1::uuid`, domain.NormalizeMBID(mbid))
	if err != nil {
		return fmt.Errorf("delete artist: %w", err)
	}
	return nil
}

func (r *pgArtistRepo) ReleaseExists(ctx context.Context, mbid string) (bool, error) {
	if r.db == nil {
		return false, nil
	}
	var exists bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM releases WHERE mbid = $1)`, mbid).Scan(&exists); err != nil {
		return false, fmt.Errorf("check release exists: %w", err)
	}
	return exists, nil
}

func (r *pgArtistRepo) MonitorReleaseGroupByMBIDOrRelease(ctx context.Context, mbid string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE release_groups SET monitored = TRUE, updated_at = NOW()
		WHERE mbid = $1 OR mbid IN (SELECT release_group_mbid FROM releases WHERE mbid = $1)`, mbid)
	if err != nil {
		return fmt.Errorf("set release group monitored: %w", err)
	}
	return nil
}

func (r *pgArtistRepo) ToggleArtistMonitoredAndCancel(ctx context.Context, mbid string) (bool, error) {
	if r.db == nil {
		return false, fmt.Errorf("store is nil")
	}
	var monitored bool
	err := withTx(ctx, r.db, "toggle artist tx", func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `
			UPDATE artists
			SET monitored = NOT monitored, updated_at = NOW()
			WHERE mbid = $1
			RETURNING monitored`, mbid).Scan(&monitored); err != nil {
			return fmt.Errorf("toggle artist monitored: %w", err)
		}
		if monitored {
			if _, err := tx.ExecContext(ctx, `
				UPDATE release_groups rg
				SET monitored = TRUE, updated_at = NOW()
				WHERE rg.artist_mbid = $1::uuid
				  AND rg.monitored = FALSE
				  AND NOT EXISTS (
				    SELECT 1 FROM daemon_state ds WHERE ds.key = 'rg_unmonitored:' || rg.mbid::text
				  )`, mbid); err != nil {
				return fmt.Errorf("monitor artist release groups: %w", err)
			}
		} else {
			if err := cancelUnstartedForArtistExec(ctx, tx, mbid); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return monitored, nil
}

func (r *pgArtistRepo) CancelUnstartedForArtist(ctx context.Context, mbid string) error {
	if r.db == nil {
		return nil
	}
	return cancelUnstartedForArtistExec(ctx, r.db, mbid)
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func cancelUnstartedForArtistExec(ctx context.Context, exec sqlExecer, mbid string) error {
	if _, err := exec.ExecContext(ctx, `
		UPDATE release_groups
		SET monitored = FALSE, updated_at = NOW()
		WHERE artist_mbid = $1`, mbid); err != nil {
		return err
	}
	if _, err := exec.ExecContext(ctx, `
		UPDATE wanted_items
		SET status = 'failed', last_error = 'artist unmonitored', updated_at = NOW()
		WHERE status IN ('pending', 'searching', 'downloading', 'staged')
		  AND (
			release_group_mbid IN (SELECT mbid FROM release_groups WHERE artist_mbid = $1)
			OR release_mbid IN (
				SELECT r.mbid FROM releases r
				JOIN release_groups rg ON rg.mbid = r.release_group_mbid
				WHERE rg.artist_mbid = $1
			)
		  )`, mbid); err != nil {
		return fmt.Errorf("fail pending artist jobs: %w", err)
	}
	if _, err := exec.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'failed', last_error = 'artist unmonitored', updated_at = NOW()
		WHERE status IN ('pending', 'running')
		  AND (
			payload->>'artist_mbid' = $1
			OR payload->>'release_group_mbid' IN (
				SELECT mbid::text FROM release_groups WHERE artist_mbid = $1
			)
			OR payload->>'release_mbid' IN (
				SELECT r.mbid::text FROM releases r
				JOIN release_groups rg ON rg.mbid = r.release_group_mbid
				WHERE rg.artist_mbid = $1
			)
		  )`, mbid); err != nil {
		return err
	}
	return nil
}

func (r *pgArtistRepo) ListReleaseGroupsByArtist(ctx context.Context, artistMBID string) ([]ReleaseGroupRow, error) {
	if r.db == nil || !domain.IsValidMBID(artistMBID) {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT mbid::text, COALESCE(artist_mbid::text, ''), title, COALESCE(primary_type, ''),
		       COALESCE(secondary_types, '{}'), COALESCE(first_release_date, ''), monitored
		FROM release_groups
		WHERE artist_mbid = $1::uuid
		ORDER BY first_release_date DESC NULLS LAST, title ASC`, domain.NormalizeMBID(artistMBID))
	if err != nil {
		return nil, fmt.Errorf("list release groups: %w", err)
	}
	defer rows.Close()
	var out []ReleaseGroupRow
	for rows.Next() {
		var rg ReleaseGroupRow
		if err := rows.Scan(&rg.MBID, &rg.ArtistMBID, &rg.Title, &rg.PrimaryType, pq.Array(&rg.SecondaryTypes), &rg.FirstReleaseDate, &rg.Monitored); err != nil {
			return nil, fmt.Errorf("scan release group: %w", err)
		}
		rg.MBID = domain.NormalizeMBID(rg.MBID)
		rg.ArtistMBID = domain.NormalizeMBID(rg.ArtistMBID)
		out = append(out, rg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate release groups: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) GetReleaseGroup(ctx context.Context, rgMBID string) (ReleaseGroupRow, bool, error) {
	if r.db == nil || !domain.IsValidMBID(rgMBID) {
		return ReleaseGroupRow{}, false, nil
	}
	var rg ReleaseGroupRow
	err := r.db.QueryRowContext(ctx, `
		SELECT mbid::text, COALESCE(artist_mbid::text, ''), title, COALESCE(primary_type, ''),
		       COALESCE(secondary_types, '{}'), COALESCE(first_release_date, ''), monitored
		FROM release_groups
		WHERE mbid = $1::uuid`, domain.NormalizeMBID(rgMBID)).
		Scan(&rg.MBID, &rg.ArtistMBID, &rg.Title, &rg.PrimaryType, pq.Array(&rg.SecondaryTypes), &rg.FirstReleaseDate, &rg.Monitored)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleaseGroupRow{}, false, nil
	}
	if err != nil {
		return ReleaseGroupRow{}, false, fmt.Errorf("get release group: %w", err)
	}
	rg.MBID = domain.NormalizeMBID(rg.MBID)
	rg.ArtistMBID = domain.NormalizeMBID(rg.ArtistMBID)
	return rg, true, nil
}

func (r *pgArtistRepo) UpsertReleaseGroup(ctx context.Context, rg domain.ReleaseGroup, artistMBID string, monitored bool) error {
	if r.db == nil || !domain.IsValidMBID(rg.MBID) {
		return nil
	}
	sec := rg.SecondaryTypes
	if sec == nil {
		sec = []string{}
	}
	var artArg any
	if domain.IsValidMBID(artistMBID) {
		artArg = domain.NormalizeMBID(artistMBID)
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO release_groups (mbid, artist_mbid, title, primary_type, secondary_types, first_release_date, monitored)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)
		ON CONFLICT (mbid) DO UPDATE SET
			artist_mbid = COALESCE(EXCLUDED.artist_mbid, release_groups.artist_mbid),
			title = EXCLUDED.title,
			primary_type = EXCLUDED.primary_type,
			secondary_types = EXCLUDED.secondary_types,
			first_release_date = EXCLUDED.first_release_date,
			updated_at = NOW()`,
		domain.NormalizeMBID(rg.MBID), artArg, rg.Title, rg.PrimaryType, pq.Array(sec), rg.FirstReleaseDate, monitored)
	if err != nil {
		return fmt.Errorf("upsert release group: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgArtistRepo) UpsertNewMonitoredReleaseGroup(ctx context.Context, rg domain.ReleaseGroup) (bool, error) {
	if r.db == nil || !domain.IsValidMBID(rg.MBID) {
		return false, nil
	}
	rgMBID := domain.NormalizeMBID(rg.MBID)
	var exists bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_groups WHERE mbid = $1)`, rgMBID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check release group exists: %w", err)
	}
	if exists {
		return false, nil
	}
	artistMBID := domain.NormalizeMBID(rg.ArtistMBID)
	if domain.IsValidMBID(artistMBID) {
		if _, err := r.db.ExecContext(ctx, `
			INSERT INTO artists (mbid, name, monitored)
			VALUES ($1::uuid, $1::text, FALSE)
			ON CONFLICT (mbid) DO NOTHING`, artistMBID); err != nil {
			return false, fmt.Errorf("seed artist %s for release group %s: %w", artistMBID, rgMBID, err)
		}
	}
	var artArg any
	if domain.IsValidMBID(artistMBID) {
		artArg = artistMBID
	}
	secTypes := rg.SecondaryTypes
	if secTypes == nil {
		secTypes = []string{}
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO release_groups (mbid, artist_mbid, title, primary_type, secondary_types, first_release_date, monitored)
		VALUES ($1, $2, $3, $4, $5, $6, TRUE)
		ON CONFLICT (mbid) DO NOTHING`,
		rgMBID, artArg, rg.Title, rg.PrimaryType, pq.Array(secTypes), rg.FirstReleaseDate,
	)
	if err != nil {
		return false, fmt.Errorf("upsert monitored release group: %w", err)
	}
	return true, nil
}

func (r *pgArtistRepo) SetReleaseGroupMonitored(ctx context.Context, rgMBID string, monitored bool) error {
	if r.db == nil || !domain.IsValidMBID(rgMBID) {
		return nil
	}
	norm := domain.NormalizeMBID(rgMBID)
	return withTx(ctx, r.db, "set release group monitored tx", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE release_groups SET monitored = $2, updated_at = NOW()
			WHERE mbid = $1::uuid`, norm, monitored); err != nil {
			return fmt.Errorf("set release group monitored: %w", err)
		}
		key := "rg_unmonitored:" + norm
		if monitored {
			if _, err := tx.ExecContext(ctx, `DELETE FROM daemon_state WHERE key = $1`, key); err != nil {
				return fmt.Errorf("clear release group unmonitored flag: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO daemon_state (key, value_json, updated_at)
				VALUES ($1, 'true', NOW())
				ON CONFLICT (key) DO UPDATE SET value_json = 'true', updated_at = NOW()`, key); err != nil {
				return fmt.Errorf("set release group unmonitored flag: %w", err)
			}
		}
		return nil
	})
}

func (r *pgArtistRepo) SetReleaseGroupsMonitoredBulk(ctx context.Context, rgMBIDs []string, monitored bool) error {
	if r.db == nil || len(rgMBIDs) == 0 {
		return nil
	}
	clean := normalizeValidMBIDs(rgMBIDs)
	if len(clean) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE release_groups SET monitored = $2, updated_at = NOW()
		WHERE mbid = ANY($1::uuid[])`, pq.Array(clean), monitored)
	if err != nil {
		return fmt.Errorf("bulk set release group monitored: %w", err)
	}
	return nil
}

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
		       COALESCE(rel.mbid::text, ''), COALESCE(rel.track_count, 0),
		       COUNT(lt.id) AS owned_count
		FROM release_groups rg
		LEFT JOIN artists a ON a.mbid = rg.artist_mbid
		LEFT JOIN releases rel ON rel.release_group_mbid = rg.mbid
		LEFT JOIN library_tracks lt ON lt.release_mbid = rel.mbid
		WHERE rg.monitored = TRUE`+filterSQL+`
		GROUP BY rg.mbid, rg.artist_mbid, a.name, rg.title, rg.primary_type, rg.secondary_types, rg.first_release_date, rel.mbid, rel.track_count
		HAVING COALESCE(rel.track_count, 0) > 0 AND COUNT(lt.id) > 0 AND COUNT(lt.id) < COALESCE(rel.track_count, 0)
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
		SELECT DISTINCT a.mbid::text
		FROM (
			SELECT artist_mbid AS mbid FROM library_tracks WHERE artist_mbid IS NOT NULL
			UNION
			SELECT album_artist_mbid AS mbid FROM library_track_meta WHERE album_artist_mbid IS NOT NULL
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

func (r *pgArtistRepo) EnsureRelease(ctx context.Context, releaseMBID, rgMBID, title, artistCredit string) error {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil
	}
	relID := domain.NormalizeMBID(releaseMBID)
	rg := domain.NormalizeMBID(rgMBID)
	if rg == relID {
		rg = ""
	}
	t := strings.TrimSpace(title)
	if t == "" {
		t = "Release " + relID[:8]
	}
	ac := strings.TrimSpace(artistCredit)
	var rgArg any
	if domain.IsValidMBID(rg) {
		rgArg = rg
		if _, err := r.db.ExecContext(ctx, `
			INSERT INTO release_groups (mbid, title, monitored)
			VALUES ($1::uuid, $2, FALSE)
			ON CONFLICT (mbid) DO NOTHING`, rg, t); err != nil {
			return fmt.Errorf("seed release group for release: %w", err)
		}
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO releases (mbid, release_group_mbid, title, artist_credit, track_count)
		VALUES ($1::uuid, $2::uuid, $3, $4, 0)
		ON CONFLICT (mbid) DO UPDATE SET
			release_group_mbid = COALESCE(EXCLUDED.release_group_mbid, NULLIF(releases.release_group_mbid, releases.mbid)),
			updated_at = NOW()`, relID, rgArg, t, ac)
	if err != nil {
		return fmt.Errorf("ensure release: %w", err)
	}
	r.bumpSeq()
	return nil
}

func (r *pgArtistRepo) UpsertRelease(ctx context.Context, rel domain.Release, rgMBID string) error {
	if r.db == nil || !domain.IsValidMBID(rel.MBID) {
		return nil
	}
	relID := domain.NormalizeMBID(rel.MBID)
	rg := domain.NormalizeMBID(rgMBID)
	if !domain.IsValidMBID(rg) {
		rg = domain.NormalizeMBID(rel.ReleaseGroupMBID)
	}
	if rg == relID {
		rg = ""
	}
	var rgArg any
	if domain.IsValidMBID(rg) {
		rgArg = rg
		if _, err := r.db.ExecContext(ctx, `
			INSERT INTO release_groups (mbid, title, monitored)
			VALUES ($1::uuid, $2, FALSE)
			ON CONFLICT (mbid) DO NOTHING`, rg, rel.Title); err != nil {
			return fmt.Errorf("seed release group: %w", err)
		}
	}
	var pseudoArg any
	if domain.IsValidMBID(rel.PseudoReleaseMBID) {
		pseudoArg = domain.NormalizeMBID(rel.PseudoReleaseMBID)
	}
	tc := rel.TrackCount
	if tc <= 0 {
		tc = len(rel.Tracks)
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO releases (
			mbid, release_group_mbid, title, artist_credit, country, status, format,
			release_date, catalog_number, label, pseudo_release_mbid, track_count
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11::uuid, $12)
		ON CONFLICT (mbid) DO UPDATE SET
			release_group_mbid = COALESCE(EXCLUDED.release_group_mbid, NULLIF(releases.release_group_mbid, releases.mbid)),
			title = EXCLUDED.title,
			artist_credit = EXCLUDED.artist_credit,
			country = EXCLUDED.country,
			status = EXCLUDED.status,
			format = EXCLUDED.format,
			release_date = EXCLUDED.release_date,
			catalog_number = EXCLUDED.catalog_number,
			label = EXCLUDED.label,
			pseudo_release_mbid = EXCLUDED.pseudo_release_mbid,
			track_count = GREATEST(EXCLUDED.track_count, releases.track_count),
			updated_at = NOW()`,
		relID, rgArg, rel.Title, rel.ArtistCredit, rel.Country, rel.Status, rel.Format,
		rel.ReleaseDate, rel.CatalogNumber, rel.Label, pseudoArg, tc)
	if err != nil {
		return fmt.Errorf("upsert release: %w", err)
	}
	r.bumpSeq()
	return nil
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

func (r *pgArtistRepo) GetArtistRule(ctx context.Context, mbid string) (domain.MonitoringRule, bool, error) {
	if r.db == nil {
		return domain.MonitoringRule{}, false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return domain.MonitoringRule{}, false, nil
	}
	var out domain.MonitoringRule
	var prim, sec pq.StringArray
	err := r.db.QueryRowContext(ctx, `
		SELECT scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order
		FROM artist_monitoring_rules
		WHERE artist_mbid = $1::uuid`, norm).Scan(
		&out.Scope, &prim, &sec, &out.QualityProfile, &out.CutoffTier, &out.MaxTier, &out.TierOrder,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MonitoringRule{}, false, nil
	}
	if err != nil {
		return domain.MonitoringRule{}, false, fmt.Errorf("get artist monitoring rule %s: %w", norm, err)
	}
	out.PrimaryTypes = []string(prim)
	out.SecondaryTypes = []string(sec)
	return out, true, nil
}

func (r *pgArtistRepo) ListArtistRules(ctx context.Context) (map[string]domain.MonitoringRule, error) {
	out := make(map[string]domain.MonitoringRule)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT artist_mbid::text, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order
		FROM artist_monitoring_rules`)
	if err != nil {
		return out, fmt.Errorf("list artist monitoring rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mbid string
		var rule domain.MonitoringRule
		var prim, sec pq.StringArray
		if err := rows.Scan(&mbid, &rule.Scope, &prim, &sec, &rule.QualityProfile, &rule.CutoffTier, &rule.MaxTier, &rule.TierOrder); err != nil {
			return out, fmt.Errorf("scan artist monitoring rule: %w", err)
		}
		rule.PrimaryTypes = []string(prim)
		rule.SecondaryTypes = []string(sec)
		out[domain.NormalizeMBID(mbid)] = rule
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("iterate artist monitoring rules: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) UpsertArtistRule(ctx context.Context, mbid string, rule domain.MonitoringRule) error {
	if r.db == nil {
		return nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return fmt.Errorf("invalid artist MBID %q", mbid)
	}
	if strings.TrimSpace(rule.Scope) == "" {
		rule.Scope = domain.DefaultMonitoringRule().Scope
	}
	prim := rule.PrimaryTypes
	if prim == nil {
		prim = []string{}
	}
	sec := rule.SecondaryTypes
	if sec == nil {
		sec = []string{}
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO artist_monitoring_rules (
			artist_mbid, scope, primary_types, secondary_types,
			quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (artist_mbid) DO UPDATE SET
			scope = EXCLUDED.scope,
			primary_types = EXCLUDED.primary_types,
			secondary_types = EXCLUDED.secondary_types,
			quality_profile = EXCLUDED.quality_profile,
			cutoff_tier = EXCLUDED.cutoff_tier,
			max_tier = EXCLUDED.max_tier,
			tier_order = EXCLUDED.tier_order,
			updated_at = NOW()`,
		norm, rule.Scope, pq.Array(prim), pq.Array(sec),
		rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
	)
	if err != nil {
		return fmt.Errorf("upsert artist monitoring rule %s: %w", norm, err)
	}
	return nil
}

func normalizeRuleArrays(rule domain.MonitoringRule) ([]string, []string) {
	prim := rule.PrimaryTypes
	if prim == nil {
		prim = []string{}
	}
	sec := rule.SecondaryTypes
	if sec == nil {
		sec = []string{}
	}
	return prim, sec
}

func (r *pgArtistRepo) GetArtistRuleAssignment(ctx context.Context, mbid string) (domain.ArtistRuleAssignment, bool, error) {
	if r.db == nil {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	var out domain.ArtistRuleAssignment
	var prim, sec pq.StringArray
	err := r.db.QueryRowContext(ctx, `
		SELECT
			amr.mode,
			COALESCE(amr.preset_id, 0),
			COALESCE(mp.name, ''),
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.scope ELSE amr.scope END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.primary_types ELSE amr.primary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.secondary_types ELSE amr.secondary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.quality_profile ELSE amr.quality_profile END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.cutoff_tier ELSE amr.cutoff_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.max_tier ELSE amr.max_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.tier_order ELSE amr.tier_order END
		FROM artist_monitoring_rules amr
		LEFT JOIN monitoring_presets mp ON mp.id = amr.preset_id
		WHERE amr.artist_mbid = $1::uuid`, norm).Scan(
		&out.Mode, &out.PresetID, &out.PresetName,
		&out.Rule.Scope, &prim, &sec,
		&out.Rule.QualityProfile, &out.Rule.CutoffTier, &out.Rule.MaxTier, &out.Rule.TierOrder,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	if err != nil {
		return domain.ArtistRuleAssignment{}, false, fmt.Errorf("get artist rule assignment %s: %w", norm, err)
	}
	out.Rule.PrimaryTypes = []string(prim)
	out.Rule.SecondaryTypes = []string(sec)
	return out, true, nil
}

func (r *pgArtistRepo) ListArtistRuleAssignments(ctx context.Context) (map[string]domain.ArtistRuleAssignment, error) {
	out := make(map[string]domain.ArtistRuleAssignment)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			amr.artist_mbid::text,
			amr.mode,
			COALESCE(amr.preset_id, 0),
			COALESCE(mp.name, ''),
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.scope ELSE amr.scope END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.primary_types ELSE amr.primary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.secondary_types ELSE amr.secondary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.quality_profile ELSE amr.quality_profile END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.cutoff_tier ELSE amr.cutoff_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.max_tier ELSE amr.max_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.tier_order ELSE amr.tier_order END
		FROM artist_monitoring_rules amr
		LEFT JOIN monitoring_presets mp ON mp.id = amr.preset_id`)
	if err != nil {
		return out, fmt.Errorf("list artist rule assignments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mbid string
		var a domain.ArtistRuleAssignment
		var prim, sec pq.StringArray
		if err := rows.Scan(
			&mbid, &a.Mode, &a.PresetID, &a.PresetName,
			&a.Rule.Scope, &prim, &sec,
			&a.Rule.QualityProfile, &a.Rule.CutoffTier, &a.Rule.MaxTier, &a.Rule.TierOrder,
		); err != nil {
			return out, fmt.Errorf("scan artist rule assignment: %w", err)
		}
		a.Rule.PrimaryTypes = []string(prim)
		a.Rule.SecondaryTypes = []string(sec)
		out[domain.NormalizeMBID(mbid)] = a
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("iterate artist rule assignments: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) UpsertArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error {
	if r.db == nil {
		return nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return fmt.Errorf("invalid artist MBID %q", mbid)
	}
	mode := strings.ToLower(strings.TrimSpace(assignment.Mode))
	switch mode {
	case domain.RuleModeDefault, domain.RuleModePreset, domain.RuleModeCustom:
	default:
		mode = domain.RuleModeCustom
	}
	var presetID any
	if mode == domain.RuleModePreset && assignment.PresetID > 0 {
		presetID = assignment.PresetID
	}
	rule := assignment.Rule
	if strings.TrimSpace(rule.Scope) == "" {
		rule = domain.DefaultMonitoringRule()
	}
	prim, sec := normalizeRuleArrays(rule)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO artist_monitoring_rules (
			artist_mbid, mode, preset_id, scope, primary_types, secondary_types,
			quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW())
		ON CONFLICT (artist_mbid) DO UPDATE SET
			mode = EXCLUDED.mode,
			preset_id = EXCLUDED.preset_id,
			scope = EXCLUDED.scope,
			primary_types = EXCLUDED.primary_types,
			secondary_types = EXCLUDED.secondary_types,
			quality_profile = EXCLUDED.quality_profile,
			cutoff_tier = EXCLUDED.cutoff_tier,
			max_tier = EXCLUDED.max_tier,
			tier_order = EXCLUDED.tier_order,
			updated_at = NOW()`,
		norm, mode, presetID, rule.Scope, pq.Array(prim), pq.Array(sec),
		rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
	)
	if err != nil {
		return fmt.Errorf("upsert artist rule assignment %s: %w", norm, err)
	}
	return nil
}

func (r *pgArtistRepo) ListMonitoringPresets(ctx context.Context) ([]domain.MonitoringPreset, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		FROM monitoring_presets
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list monitoring presets: %w", err)
	}
	defer rows.Close()
	var out []domain.MonitoringPreset
	for rows.Next() {
		var p domain.MonitoringPreset
		var prim, sec pq.StringArray
		var updatedAt time.Time
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Rule.Scope, &prim, &sec,
			&p.Rule.QualityProfile, &p.Rule.CutoffTier, &p.Rule.MaxTier, &p.Rule.TierOrder, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan monitoring preset: %w", err)
		}
		p.Rule.PrimaryTypes = []string(prim)
		p.Rule.SecondaryTypes = []string(sec)
		p.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate monitoring presets: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) GetMonitoringPreset(ctx context.Context, id int64) (domain.MonitoringPreset, bool, error) {
	if r.db == nil || id <= 0 {
		return domain.MonitoringPreset{}, false, nil
	}
	var p domain.MonitoringPreset
	var prim, sec pq.StringArray
	var updatedAt time.Time
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		FROM monitoring_presets
		WHERE id = $1`, id).Scan(
		&p.ID, &p.Name, &p.Rule.Scope, &prim, &sec,
		&p.Rule.QualityProfile, &p.Rule.CutoffTier, &p.Rule.MaxTier, &p.Rule.TierOrder, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MonitoringPreset{}, false, nil
	}
	if err != nil {
		return domain.MonitoringPreset{}, false, fmt.Errorf("get monitoring preset %d: %w", id, err)
	}
	p.Rule.PrimaryTypes = []string(prim)
	p.Rule.SecondaryTypes = []string(sec)
	p.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return p, true, nil
}

func (r *pgArtistRepo) UpsertMonitoringPreset(ctx context.Context, preset domain.MonitoringPreset) (domain.MonitoringPreset, error) {
	if r.db == nil {
		return preset, nil
	}
	name := strings.TrimSpace(preset.Name)
	if name == "" {
		return domain.MonitoringPreset{}, fmt.Errorf("preset name is required")
	}
	rule := preset.Rule
	if strings.TrimSpace(rule.Scope) == "" {
		rule = domain.DefaultMonitoringRule()
	}
	prim, sec := normalizeRuleArrays(rule)
	var updatedAt time.Time
	if preset.ID > 0 {
		err := r.db.QueryRowContext(ctx, `
			UPDATE monitoring_presets
			SET name = $2, scope = $3, primary_types = $4, secondary_types = $5,
			    quality_profile = $6, cutoff_tier = $7, max_tier = $8, tier_order = $9, updated_at = NOW()
			WHERE id = $1
			RETURNING id, updated_at`,
			preset.ID, name, rule.Scope, pq.Array(prim), pq.Array(sec),
			rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
		).Scan(&preset.ID, &updatedAt)
		if err != nil {
			return domain.MonitoringPreset{}, fmt.Errorf("update monitoring preset %d: %w", preset.ID, err)
		}
	} else {
		err := r.db.QueryRowContext(ctx, `
			INSERT INTO monitoring_presets (
				name, scope, primary_types, secondary_types,
				quality_profile, cutoff_tier, max_tier, tier_order, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
			ON CONFLICT (name) DO UPDATE SET
				scope = EXCLUDED.scope,
				primary_types = EXCLUDED.primary_types,
				secondary_types = EXCLUDED.secondary_types,
				quality_profile = EXCLUDED.quality_profile,
				cutoff_tier = EXCLUDED.cutoff_tier,
				max_tier = EXCLUDED.max_tier,
				tier_order = EXCLUDED.tier_order,
				updated_at = NOW()
			RETURNING id, updated_at`,
			name, rule.Scope, pq.Array(prim), pq.Array(sec),
			rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
		).Scan(&preset.ID, &updatedAt)
		if err != nil {
			return domain.MonitoringPreset{}, fmt.Errorf("upsert monitoring preset %q: %w", name, err)
		}
	}
	preset.Name = name
	preset.Rule = rule
	preset.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return preset, nil
}

func (r *pgArtistRepo) DeleteMonitoringPreset(ctx context.Context, id int64) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE artist_monitoring_rules
		SET mode = 'default', preset_id = NULL, updated_at = NOW()
		WHERE preset_id = $1`, id); err != nil {
		return fmt.Errorf("reset artists for deleted preset %d: %w", id, err)
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM monitoring_presets WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete monitoring preset %d: %w", id, err)
	}
	return nil
}
