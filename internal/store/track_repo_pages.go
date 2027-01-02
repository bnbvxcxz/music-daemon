package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func buildTrackPageWhere(q TrackPageQuery) (string, []any) {
	var conds []string
	var args []any
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	if trimmed := strings.TrimSpace(q.Query); trimmed != "" {
		folded := domain.FoldSearchText(trimmed)
		if folded == "" {
			folded = strings.ToLower(trimmed)
		}
		pat := "%" + esc.Replace(folded) + "%"
		args = append(args, pat)
		p := fmt.Sprintf("$%d", len(args))
		conds = append(conds, fmt.Sprintf(`lt.search_norm LIKE %s ESCAPE '\'`, p))
	}
	switch q.Root {
	case "readonly":
		conds = append(conds, `lt.read_only = TRUE`)
	case "writable":
		conds = append(conds, `lt.read_only = FALSE`)
	}
	if g := strings.TrimSpace(q.Genre); g != "" {
		pat := "%" + esc.Replace(strings.ToLower(g)) + "%"
		args = append(args, pat)
		conds = append(conds, fmt.Sprintf(`LOWER(m.genres) LIKE $%d ESCAPE '\'`, len(args)))
	}
	switch q.MatchStatus {
	case "matched":
		conds = append(conds, `lt.release_mbid IS NOT NULL`)
	case "unmatched":
		conds = append(conds, `lt.release_mbid IS NULL`)
	}
	switch q.QualityFilter {
	case "lossless":
		conds = append(conds, `LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac', 'aiff', 'wv')`)
	case "lossy":
		conds = append(conds, `LOWER(COALESCE(m.format, '')) NOT IN ('flac', 'wav', 'alac', 'aiff', 'wv', '')`)
	}
	if q.Starred {
		conds = append(conds, `lt.starred = TRUE`)
	}
	if q.StarredCutoff {
		conds = append(conds, `lt.starred = TRUE AND lt.ignore_cutoff = FALSE AND NOT (LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac', 'aiff') AND COALESCE(m.bit_depth, 0) IN (0, 16, 24))`)
	}
	if q.ShowDismissed {
		conds = append(conds, `lt.ignore_mb_matching = TRUE`)
	} else {
		conds = append(conds, `lt.ignore_mb_matching = FALSE`)
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func trackPageOrderBy(sortCol, dir string) string {
	d := "ASC"
	if strings.EqualFold(dir, "desc") {
		d = "DESC"
	}
	switch sortCol {
	case "title":
		return fmt.Sprintf("ORDER BY LOWER(lt.track_title) %s, lt.id %s", d, d)
	case "artist", "alb_artist":
		return fmt.Sprintf("ORDER BY LOWER(lt.artist_credit) %s, lt.id %s", d, d)
	case "album":
		return fmt.Sprintf("ORDER BY LOWER(lt.album_title) %s, lt.id %s", d, d)
	case "year":
		return fmt.Sprintf("ORDER BY COALESCE(m.year, 0) %s, LOWER(lt.album_title) ASC, lt.track_number ASC, lt.id ASC", d)
	case "quality":
		return fmt.Sprintf("ORDER BY COALESCE(m.bit_depth, 0) %s, COALESCE(m.sample_rate, 0) %s, COALESCE(m.bitrate_kbps, 0) %s, LOWER(lt.track_title) ASC, lt.id ASC", d, d, d)
	case "ctime":
		return fmt.Sprintf("ORDER BY COALESCE(m.ctime, lt.created_at) %s, lt.id %s", d, d)
	case "last_added":
		return fmt.Sprintf("ORDER BY lt.created_at %s, lt.id %s", d, d)
	default:
		return fmt.Sprintf("ORDER BY LOWER(lt.track_title) %s, lt.id %s", d, d)
	}
}

func encodeKeysetCursor(parts ...string) string {
	raw, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeKeysetCursor(cursor string, wantLen int) ([]string, bool) {
	if strings.TrimSpace(cursor) == "" {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(cursor))
	if err != nil {
		return nil, false
	}
	var parts []string
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) != wantLen {
		return nil, false
	}
	return parts, true
}

func trackKeysetInfo(sortCol, dir string, cursor string) (colExpr string, op string, val any, idVal int64, ok bool) {
	d := sortDir(dir)
	op = ">"
	if d == "DESC" {
		op = "<"
	}
	parts, decOK := decodeKeysetCursor(cursor, 2)
	if !decOK {
		return "", "", nil, 0, false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return "", "", nil, 0, false
	}
	switch sortCol {
	case "artist", "alb_artist":
		return "LOWER(lt.artist_credit)", op, parts[0], id, true
	case "album":
		return "LOWER(lt.album_title)", op, parts[0], id, true
	case "last_added":
		t, tErr := time.Parse(time.RFC3339Nano, parts[0])
		if tErr != nil {
			return "", "", nil, 0, false
		}
		return "lt.created_at", op, t, id, true
	case "", "title":
		return "LOWER(lt.track_title)", op, parts[0], id, true
	default:
		return "", "", nil, 0, false
	}
}

func nextTrackCursor(sortCol string, row LibraryTrackRow) string {
	switch sortCol {
	case "artist", "alb_artist":
		return encodeKeysetCursor(strings.ToLower(row.ArtistCredit), strconv.FormatInt(row.ID, 10))
	case "album":
		return encodeKeysetCursor(strings.ToLower(row.AlbumTitle), strconv.FormatInt(row.ID, 10))
	case "last_added":
		return encodeKeysetCursor(row.CreatedAt.UTC().Format(time.RFC3339Nano), strconv.FormatInt(row.ID, 10))
	case "", "title":
		return encodeKeysetCursor(strings.ToLower(row.TrackTitle), strconv.FormatInt(row.ID, 10))
	default:
		return ""
	}
}

func (r *pgTrackRepo) listUnfilteredTracksPage(ctx context.Context, q TrackPageQuery, orderSQL string, limit, offset int) ([]LibraryTrackRow, int, string, error) {
	total := q.KnownTotal
	if total <= 0 {
		if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks`).Scan(&total); err != nil {
			return nil, 0, "", fmt.Errorf("ListTracksPage count: %w", err)
		}
	}
	if strings.Contains(orderSQL, "m.") {
		rows, err := r.queryTracks(ctx, "ListTracksPage", fmt.Sprintf("%s LIMIT $1 OFFSET $2", orderSQL), limit, offset)
		return rows, total, "", err
	}
	var pageSQL string
	var qArgs []any
	if colExpr, op, val, idVal, ok := trackKeysetInfo(q.Sort, q.Dir, q.Cursor); ok {
		pageSQL = fmt.Sprintf(`
			WITH paged AS (
				SELECT lt.id, row_number() OVER () AS rn
				FROM (SELECT id FROM library_tracks lt WHERE (%s, lt.id) %s ($1, $2) %s LIMIT $3) lt
			)
			SELECT %s
			FROM paged p
			JOIN library_tracks lt ON lt.id = p.id
			LEFT JOIN library_track_meta m ON m.path = lt.path
			ORDER BY p.rn ASC`, colExpr, op, orderSQL, trackSelectCols)
		qArgs = []any{val, idVal, limit + 1}
	} else {
		pageSQL = fmt.Sprintf(`
			WITH paged AS (
				SELECT lt.id, row_number() OVER () AS rn
				FROM (SELECT id FROM library_tracks lt %s LIMIT $1 OFFSET $2) lt
			)
			SELECT %s
			FROM paged p
			JOIN library_tracks lt ON lt.id = p.id
			LEFT JOIN library_track_meta m ON m.path = lt.path
			ORDER BY p.rn ASC`, orderSQL, trackSelectCols)
		qArgs = []any{limit + 1, offset}
	}
	qRows, err := r.db.QueryContext(ctx, pageSQL, qArgs...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListTracksPage: %w", err)
	}
	defer qRows.Close()
	rows, err := scanTrackRows(qRows)
	if err != nil {
		return nil, 0, "", err
	}
	var nextCursor string
	if len(rows) > limit {
		rows = rows[:limit]
		nextCursor = nextTrackCursor(q.Sort, rows[len(rows)-1])
	}
	return rows, total, nextCursor, nil
}

func (r *pgTrackRepo) ListTracksPage(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, error) {
	rows, total, _, err := r.ListTracksPageWithCursor(ctx, q)
	return rows, total, err
}

func (r *pgTrackRepo) ListTracksPageWithCursor(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, string, error) {
	if r.db == nil {
		return nil, 0, "", nil
	}
	whereSQL, args := buildTrackPageWhere(q)
	limit := clampPageLimit(q.Limit, 50, 500)
	offset := max(0, q.Offset)
	orderSQL := trackPageOrderBy(q.Sort, q.Dir)

	if whereSQL == "" {
		return r.listUnfilteredTracksPage(ctx, q, orderSQL, limit, offset)
	}
	if whereSQL == "WHERE lt.ignore_mb_matching = FALSE" {
		var hasDismissed bool
		if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM library_tracks WHERE ignore_mb_matching = TRUE)`).Scan(&hasDismissed); err == nil && !hasDismissed {
			return r.listUnfilteredTracksPage(ctx, q, orderSQL, limit, offset)
		}
	}

	var total int
	countFrom := "FROM library_tracks lt"
	if strings.Contains(whereSQL, "m.") {
		countFrom = trackFromJoin
	}
	if err := r.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) %s %s", countFrom, whereSQL), args...).Scan(&total); err != nil {
		return nil, 0, "", fmt.Errorf("ListTracksPage count: %w", err)
	}
	if !strings.Contains(orderSQL, "m.") {
		if colExpr, op, val, idVal, ok := trackKeysetInfo(q.Sort, q.Dir, q.Cursor); ok {
			ksWhere := fmt.Sprintf("%s AND (%s, lt.id) %s ($%d, $%d)", whereSQL, colExpr, op, len(args)+1, len(args)+2)
			ksArgs := append(append([]any{}, args...), val, idVal, limit+1)
			rows, err := r.queryTracks(ctx, "ListTracksPage", fmt.Sprintf("%s %s LIMIT $%d", ksWhere, orderSQL, len(ksArgs)), ksArgs...)
			if err != nil {
				return nil, 0, "", err
			}
			var nextCursor string
			if len(rows) > limit {
				rows = rows[:limit]
				nextCursor = nextTrackCursor(q.Sort, rows[len(rows)-1])
			}
			return rows, total, nextCursor, nil
		}
	}
	rows, err := r.queryTracks(ctx, "ListTracksPage", fmt.Sprintf("%s %s LIMIT $%d OFFSET $%d", whereSQL, orderSQL, len(args)+1, len(args)+2), append(args, limit, offset)...)
	if err != nil {
		return nil, 0, "", err
	}
	var nextCursor string
	if offset == 0 && len(rows) == limit && !strings.Contains(orderSQL, "m.") {
		nextCursor = nextTrackCursor(q.Sort, rows[len(rows)-1])
	}
	return rows, total, nextCursor, nil
}

func (r *pgTrackRepo) ListAlbumsPage(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, error) {
	rows, total, _, err := r.ListAlbumsPageWithCursor(ctx, q)
	return rows, total, err
}

func (r *pgTrackRepo) ListAlbumsPageWithCursor(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, string, error) {
	if r.db == nil {
		return nil, 0, "", nil
	}
	limit := clampPageLimit(q.Limit, 48, 500)
	offset := max(0, q.Offset)
	d := sortDir(q.Dir)

	if q.Genre == "" && !q.Starred && !q.StarredCutoff && !q.GroupByRG {
		return r.listAlbumsFromSummaryWithCursor(ctx, q, d, limit, offset)
	}

	whereSQL, args := buildTrackPageWhere(TrackPageQuery{
		Query:         q.Query,
		Genre:         q.Genre,
		Starred:       q.Starred,
		StarredCutoff: q.StarredCutoff,
	})
	dirExpr := `CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END`
	groupExpr := `CASE
		WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
		ELSE 'dir:' || ` + dirExpr + ` || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
	END`
	if q.GroupByRG {
		groupExpr = `CASE
			WHEN lt.release_mbid IS NOT NULL AND m.release_group_mbid <> '' THEN 'rg:' || m.release_group_mbid::text
			WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
			ELSE 'dir:' || ` + dirExpr + ` || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
		END`
	}
	needsMeta := q.GroupByRG || strings.Contains(whereSQL, "m.") || q.Sort == "ctime" || q.Sort == "alb_artist" || q.Sort == "year"
	querySQL, queryArgs := buildFilteredAlbumsQuery(q, d, whereSQL, groupExpr, args, needsMeta, limit, offset)
	rows, err := r.db.QueryContext(ctx, querySQL, queryArgs...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListAlbumsPage: %w", err)
	}
	defer rows.Close()
	out, total, err := scanAlbumPageRows(rows, "ListAlbumsPage", true)
	if err != nil {
		return nil, 0, "", err
	}
	if whereSQL == "" && q.KnownTotal > 0 && strings.TrimSpace(q.Cursor) != "" {
		total = q.KnownTotal
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = nextAlbumSummaryCursor(q.Sort, last, strconv.FormatInt(last.FirstTrackID, 10))
	}
	return out, total, nextCursor, nil
}

func buildFilteredAlbumsQuery(q AlbumPageQuery, d, whereSQL, groupExpr string, args []any, needsMeta bool, limit, offset int) (string, []any) {
	if !needsMeta {
		titleExpr := `LOWER(COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album'))`
		artistExpr := `LOWER(COALESCE(NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist'))`
		createdExpr := `MAX(lt.created_at)`
		orderBy := fmt.Sprintf("ORDER BY %s %s, %s ASC", titleExpr, d, artistExpr)
		if q.Sort == "last_added" {
			orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", createdExpr, d, titleExpr)
		}
		havingSQL := ""
		var limitSQL string
		if ksSQL, ksArgs, ok := albumFilteredKeyset(q.Sort, d, q.Cursor, len(args)+1, titleExpr, artistExpr, createdExpr, createdExpr, "0"); ok {
			havingSQL = "HAVING " + ksSQL
			args = append(args, ksArgs...)
			args = append(args, limit+1)
			limitSQL = fmt.Sprintf("LIMIT $%d", len(args))
		} else {
			args = append(args, limit+1, offset)
			limitSQL = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(args)-1, len(args))
		}
		return fmt.Sprintf(`
			WITH paged AS (
				SELECT MIN(lt.id) AS first_track_id,
				       MIN(lt.path) AS first_track_path,
				       COALESCE(MAX(lt.release_mbid::text), '') AS release_mbid,
				       NULLIF(MAX(lt.artist_credit), '') AS artist_credit,
				       COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album') AS title,
				       COUNT(*) AS track_count,
				       GREATEST(1, COUNT(DISTINCT NULLIF(lt.disc_number, 0))) AS disc_count,
				       BOOL_AND(lt.read_only) AS read_only,
				       MAX(lt.created_at) AS created_at,
				       COUNT(*) OVER() AS total_count
				FROM library_tracks lt
				%s
				GROUP BY %s
				%s
				%s
				%s
			)
			SELECT p.first_track_id, p.first_track_path, p.release_mbid,
			       COALESCE(m.release_group_mbid, '') AS release_group_mbid,
			       COALESCE(NULLIF(m.album_artist, ''), p.artist_credit, 'Unknown Artist') AS album_artist,
			       p.title, COALESCE(m.year, 0) AS year,
			       p.track_count, p.disc_count, p.read_only,
			       COALESCE(m.bitrate_kbps, 0) AS bitrate_kbps,
			       COALESCE(m.bit_depth, 0) AS bit_depth,
			       COALESCE(m.sample_rate, 0) AS sample_rate,
			       p.created_at,
			       COALESCE(m.ctime, p.created_at) AS ctime,
			       p.total_count
			FROM paged p
			LEFT JOIN library_track_meta m ON m.path = p.first_track_path`,
			whereSQL, groupExpr, havingSQL, orderBy, limitSQL), args
	}

	titleExpr := `LOWER(COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album'))`
	artistExpr := `LOWER(COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), MAX(lt.artist_credit), 'Unknown Artist'))`
	createdExpr := `MAX(lt.created_at)`
	ctimeExpr := `MAX(COALESCE(m.ctime, lt.created_at))`
	yearExpr := `COALESCE(MAX(m.year), 0)`
	var orderBy string
	switch q.Sort {
	case "ctime":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC, MIN(lt.id) ASC", ctimeExpr, d, titleExpr)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC, MIN(lt.id) ASC", createdExpr, d, titleExpr)
	case "alb_artist":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC, MIN(lt.id) ASC", artistExpr, d, titleExpr)
	case "year":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC, MIN(lt.id) ASC", yearExpr, d, titleExpr)
	default:
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC, MIN(lt.id) ASC", titleExpr, d, artistExpr)
	}
	havingSQL := ""
	var limitSQL string
	if ksSQL, ksArgs, ok := albumFilteredKeyset(q.Sort, d, q.Cursor, len(args)+1, titleExpr, artistExpr, createdExpr, ctimeExpr, yearExpr); ok {
		havingSQL = "HAVING " + ksSQL
		args = append(args, ksArgs...)
		args = append(args, limit+1)
		limitSQL = fmt.Sprintf("LIMIT $%d", len(args))
	} else {
		args = append(args, limit+1, offset)
		limitSQL = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	return fmt.Sprintf(`
		SELECT MIN(lt.id) AS first_track_id,
		       MIN(lt.path) AS first_track_path,
		       COALESCE(MAX(lt.release_mbid::text), '') AS release_mbid,
		       COALESCE(MAX(m.release_group_mbid::text), '') AS release_group_mbid,
		       COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist') AS album_artist,
		       COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album') AS title,
		       COALESCE(MAX(m.year), 0) AS year,
		       COUNT(*) AS track_count,
		       GREATEST(1, COUNT(DISTINCT NULLIF(lt.disc_number, 0))) AS disc_count,
		       BOOL_AND(lt.read_only) AS read_only,
		       COALESCE(MAX(m.bitrate_kbps), 0) AS bitrate_kbps,
		       COALESCE(MAX(m.bit_depth), 0) AS bit_depth,
		       COALESCE(MAX(m.sample_rate), 0) AS sample_rate,
		       MAX(lt.created_at) AS created_at,
		       MAX(COALESCE(m.ctime, lt.created_at)) AS ctime,
		       COUNT(*) OVER() AS total_count
		%s
		%s
		GROUP BY %s
		%s
		%s
		%s`,
		trackFromJoin, whereSQL, groupExpr, havingSQL, orderBy, limitSQL), args
}

const recentAlbumsQuerySQL = `
	WITH recent AS (
		SELECT lt.id, lt.path, lt.release_mbid, lt.artist_credit, lt.album_title,
		       lt.disc_number, lt.read_only, lt.created_at,
		       COALESCE(m.release_group_mbid, '') AS release_group_mbid,
		       COALESCE(m.album_artist, '') AS album_artist,
		       COALESCE(m.year, 0) AS year,
		       COALESCE(m.bitrate_kbps, 0) AS bitrate_kbps,
		       COALESCE(m.bit_depth, 0) AS bit_depth,
		       COALESCE(m.sample_rate, 0) AS sample_rate,
		       COALESCE(m.ctime, lt.created_at) AS ctime
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		ORDER BY lt.created_at DESC, lt.id DESC
		LIMIT 200
	)
	SELECT MIN(id) AS first_track_id,
	       MIN(path) AS first_track_path,
	       COALESCE(MAX(release_mbid::text), '') AS release_mbid,
	       COALESCE(MAX(release_group_mbid), '') AS release_group_mbid,
	       COALESCE(NULLIF(MAX(NULLIF(album_artist, '')), ''), NULLIF(MAX(artist_credit), ''), 'Unknown Artist') AS album_artist,
	       COALESCE(NULLIF(MAX(album_title), ''), 'Unknown Album') AS title,
	       COALESCE(MAX(year), 0) AS year,
	       COUNT(*) AS track_count,
	       GREATEST(1, COUNT(DISTINCT NULLIF(disc_number, 0))) AS disc_count,
	       BOOL_AND(read_only) AS read_only,
	       COALESCE(MAX(bitrate_kbps), 0) AS bitrate_kbps,
	       COALESCE(MAX(bit_depth), 0) AS bit_depth,
	       COALESCE(MAX(sample_rate), 0) AS sample_rate,
	       MAX(created_at) AS created_at,
	       MAX(ctime) AS ctime
	FROM recent
	GROUP BY CASE
		WHEN release_mbid IS NOT NULL THEN 'rel:' || release_mbid::text
		ELSE 'dir:' || (CASE WHEN strpos(path, '/') > 0 THEN left(path, length(path) - strpos(reverse(path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(album_title, ''), 'Unknown Album'))
	END
	ORDER BY MAX(created_at) DESC, LOWER(COALESCE(NULLIF(MAX(album_title), ''), 'Unknown Album')) ASC
	LIMIT $1`

// ListRecentAlbums aggregates recent albums from only the newest 200 tracks
// via idx_library_tracks_created_at_id instead of scanning the full library.
func (r *pgTrackRepo) ListRecentAlbums(ctx context.Context, limit int) ([]AlbumPageRow, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, recentAlbumsQuerySQL, clampPageLimit(limit, 4, 48))
	if err != nil {
		return nil, fmt.Errorf("ListRecentAlbums: %w", err)
	}
	defer rows.Close()
	out, _, err := scanAlbumPageRows(rows, "ListRecentAlbums", false)
	return out, err
}

func scanAlbumPageRows(rows *sql.Rows, op string, withTotal bool) ([]AlbumPageRow, int, error) {
	var out []AlbumPageRow
	var total int
	for rows.Next() {
		var row AlbumPageRow
		dest := []any{
			&row.FirstTrackID, &row.FirstTrackPath, &row.ReleaseMBID, &row.ReleaseGroupMBID,
			&row.AlbumArtist, &row.Title, &row.Year, &row.TrackCount, &row.DiscCount,
			&row.ReadOnly, &row.BitrateKbps, &row.BitDepth, &row.SampleRate,
			&row.CreatedAt, &row.Ctime,
		}
		if withTotal {
			dest = append(dest, &total)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, 0, fmt.Errorf("%s scan: %w", op, err)
		}
		row.ReleaseMBID = domain.NormalizeMBID(row.ReleaseMBID)
		row.ReleaseGroupMBID = domain.NormalizeMBID(row.ReleaseGroupMBID)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("%s rows: %w", op, err)
	}
	return out, total, nil
}

func albumFilteredKeyset(sortCol, dir, cursor string, argOffset int, titleExpr, artistExpr, createdExpr, ctimeExpr, yearExpr string) (condSQL string, args []any, ok bool) {
	parts, decOK := decodeKeysetCursor(cursor, 3)
	if !decOK {
		parts2, ok2 := decodeKeysetCursor(cursor, 2)
		if !ok2 {
			return "", nil, false
		}
		parts = []string{parts2[0], parts2[1], "0"}
	}
	idTie, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", nil, false
	}
	op := ">"
	if dir == "DESC" {
		op = "<"
	}
	p1 := fmt.Sprintf("$%d", argOffset)
	p2 := fmt.Sprintf("$%d", argOffset+1)
	p3 := fmt.Sprintf("$%d", argOffset+2)
	idExpr := "MIN(lt.id)"
	switch sortCol {
	case "alb_artist":
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND (%s > %s OR (%s = %s AND %s > %s))))", artistExpr, op, p1, artistExpr, p1, titleExpr, p2, titleExpr, p2, idExpr, p3), []any{parts[0], parts[1], idTie}, true
	case "ctime":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND (%s > %s OR (%s = %s AND %s > %s))))", ctimeExpr, op, p1, ctimeExpr, p1, titleExpr, p2, titleExpr, p2, idExpr, p3), []any{t, parts[1], idTie}, true
	case "last_added":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND (%s > %s OR (%s = %s AND %s > %s))))", createdExpr, op, p1, createdExpr, p1, titleExpr, p2, titleExpr, p2, idExpr, p3), []any{t, parts[1], idTie}, true
	case "year":
		yr, err := strconv.Atoi(parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND (%s > %s OR (%s = %s AND %s > %s))))", yearExpr, op, p1, yearExpr, p1, titleExpr, p2, titleExpr, p2, idExpr, p3), []any{yr, parts[1], idTie}, true
	case "", "title":
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND (%s > %s OR (%s = %s AND %s > %s))))", titleExpr, op, p1, titleExpr, p1, artistExpr, p2, artistExpr, p2, idExpr, p3), []any{parts[0], parts[1], idTie}, true
	default:
		return "", nil, false
	}
}

func albumSummaryKeyset(sortCol, dir, cursor string, argOffset int) (condSQL string, args []any, ok bool) {
	parts, decOK := decodeKeysetCursor(cursor, 3)
	if !decOK {
		parts2, ok2 := decodeKeysetCursor(cursor, 2)
		if !ok2 {
			return "", nil, false
		}
		parts = []string{parts2[0], parts2[1], ""}
	}
	op := ">"
	if dir == "DESC" {
		op = "<"
	}
	p1 := fmt.Sprintf("$%d", argOffset)
	p2 := fmt.Sprintf("$%d", argOffset+1)
	p3 := fmt.Sprintf("$%d", argOffset+2)
	switch sortCol {
	case "alb_artist":
		return fmt.Sprintf("(LOWER(album_artist) %s %s OR (LOWER(album_artist) = %s AND (LOWER(title) > %s OR (LOWER(title) = %s AND album_key > %s))))", op, p1, p1, p2, p2, p3), []any{parts[0], parts[1], parts[2]}, true
	case "ctime":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(ctime %s %s OR (ctime = %s AND (LOWER(title) > %s OR (LOWER(title) = %s AND album_key > %s))))", op, p1, p1, p2, p2, p3), []any{t, parts[1], parts[2]}, true
	case "last_added":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(created_at %s %s OR (created_at = %s AND (LOWER(title) > %s OR (LOWER(title) = %s AND album_key > %s))))", op, p1, p1, p2, p2, p3), []any{t, parts[1], parts[2]}, true
	case "year":
		yr, err := strconv.Atoi(parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(year %s %s OR (year = %s AND (LOWER(title) > %s OR (LOWER(title) = %s AND album_key > %s))))", op, p1, p1, p2, p2, p3), []any{yr, parts[1], parts[2]}, true
	case "", "title":
		return fmt.Sprintf("(LOWER(title) %s %s OR (LOWER(title) = %s AND (LOWER(album_artist) > %s OR (LOWER(album_artist) = %s AND album_key > %s))))", op, p1, p1, p2, p2, p3), []any{parts[0], parts[1], parts[2]}, true
	default:
		return "", nil, false
	}
}

func nextAlbumSummaryCursor(sortCol string, row AlbumPageRow, albumKey string) string {
	switch sortCol {
	case "alb_artist":
		return encodeKeysetCursor(strings.ToLower(row.AlbumArtist), strings.ToLower(row.Title), albumKey)
	case "ctime":
		return encodeKeysetCursor(row.Ctime.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Title), albumKey)
	case "last_added":
		return encodeKeysetCursor(row.CreatedAt.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Title), albumKey)
	case "year":
		return encodeKeysetCursor(strconv.Itoa(row.Year), strings.ToLower(row.Title), albumKey)
	default:
		return encodeKeysetCursor(strings.ToLower(row.Title), strings.ToLower(row.AlbumArtist), albumKey)
	}
}

func (r *pgTrackRepo) listAlbumsFromSummaryWithCursor(ctx context.Context, q AlbumPageQuery, dir string, limit, offset int) ([]AlbumPageRow, int, string, error) {
	var conds []string
	var args []any
	if trimmed := strings.TrimSpace(q.Query); trimmed != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		pat := "%" + esc.Replace(strings.ToLower(trimmed)) + "%"
		args = append(args, pat)
		conds = append(conds, `(LOWER(title) LIKE $1 ESCAPE '\' OR LOWER(album_artist) LIKE $1 ESCAPE '\')`)
	}
	total := q.KnownTotal
	if len(conds) > 0 || total <= 0 {
		whereCount := ""
		if len(conds) > 0 {
			whereCount = "WHERE " + strings.Join(conds, " AND ")
		}
		if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_album_summaries "+whereCount, args...).Scan(&total); err != nil {
			return nil, 0, "", fmt.Errorf("ListAlbumsPage summary count: %w", err)
		}
	}
	var orderBy string
	switch q.Sort {
	case "ctime":
		orderBy = fmt.Sprintf("ORDER BY ctime %s, LOWER(title) ASC, album_key ASC", dir)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY created_at %s, LOWER(title) ASC, album_key ASC", dir)
	case "alb_artist":
		orderBy = fmt.Sprintf("ORDER BY LOWER(album_artist) %s, LOWER(title) ASC, album_key ASC", dir)
	case "year":
		orderBy = fmt.Sprintf("ORDER BY year %s, LOWER(title) ASC, album_key ASC", dir)
	default:
		orderBy = fmt.Sprintf("ORDER BY LOWER(title) %s, LOWER(album_artist) ASC, album_key ASC", dir)
	}
	var limitSQL string
	pageArgs := append([]any{}, args...)
	if ksSQL, ksArgs, ok := albumSummaryKeyset(q.Sort, dir, q.Cursor, len(pageArgs)+1); ok {
		conds = append(conds, ksSQL)
		pageArgs = append(pageArgs, ksArgs...)
		pageArgs = append(pageArgs, limit+1)
		limitSQL = fmt.Sprintf("LIMIT $%d", len(pageArgs))
	} else {
		pageArgs = append(pageArgs, limit+1, offset)
		limitSQL = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(pageArgs)-1, len(pageArgs))
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = "WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT first_track_id, first_track_path, release_mbid, release_group_mbid,
		       album_artist, title, year, track_count, disc_count, read_only,
		       bitrate_kbps, bit_depth, sample_rate, created_at, ctime, album_key
		FROM library_album_summaries
		%s
		%s
		%s`, whereSQL, orderBy, limitSQL), pageArgs...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListAlbumsPage summary: %w", err)
	}
	defer rows.Close()
	var out []AlbumPageRow
	var albumKeys []string
	for rows.Next() {
		var row AlbumPageRow
		var relMBID, rgMBID, albumKey string
		if err := rows.Scan(
			&row.FirstTrackID, &row.FirstTrackPath, &relMBID, &rgMBID,
			&row.AlbumArtist, &row.Title, &row.Year, &row.TrackCount, &row.DiscCount, &row.ReadOnly,
			&row.BitrateKbps, &row.BitDepth, &row.SampleRate, &row.CreatedAt, &row.Ctime, &albumKey,
		); err != nil {
			return nil, 0, "", fmt.Errorf("ListAlbumsPage summary scan: %w", err)
		}
		row.ReleaseMBID = domain.NormalizeMBID(relMBID)
		row.ReleaseGroupMBID = domain.NormalizeMBID(rgMBID)
		out = append(out, row)
		albumKeys = append(albumKeys, albumKey)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListAlbumsPage summary rows: %w", err)
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		nextCursor = nextAlbumSummaryCursor(q.Sort, out[len(out)-1], albumKeys[limit-1])
	}
	return out, total, nextCursor, nil
}

func (r *pgTrackRepo) ListArtistsPage(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, error) {
	rows, total, _, err := r.ListArtistsPageWithCursor(ctx, q)
	return rows, total, err
}

func (r *pgTrackRepo) ListArtistsPageWithCursor(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, string, error) {
	if r.db == nil {
		return nil, 0, "", nil
	}
	limit := clampPageLimit(q.Limit, 48, 500)
	offset := max(0, q.Offset)
	d := sortDir(q.Dir)
	if q.Genre == "" && !q.Starred && !q.StarredCutoff && !strings.EqualFold(q.ArtistMode, "track_artists") {
		return r.listArtistsFromSummaryWithCursor(ctx, q, d, limit, offset)
	}
	whereSQL, args := buildTrackPageWhere(TrackPageQuery{
		Query:         q.Query,
		Genre:         q.Genre,
		Starred:       q.Starred,
		StarredCutoff: q.StarredCutoff,
	})
	artistExpr := `COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')`
	if strings.EqualFold(q.ArtistMode, "track_artists") {
		artistExpr = `COALESCE(NULLIF(lt.artist_credit, ''), NULLIF(m.album_artist, ''), 'Unknown Artist')`
	}
	var orderBy string
	var outerOrderBy string
	switch q.Sort {
	case "ctime":
		orderBy = fmt.Sprintf("ORDER BY MAX(COALESCE(m.ctime, lt.created_at)) %s, LOWER(MIN(%s)) ASC", d, artistExpr)
		outerOrderBy = fmt.Sprintf("ORDER BY ctime %s, LOWER(name) ASC", d)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY MAX(lt.created_at) %s, LOWER(MIN(%s)) ASC", d, artistExpr)
		outerOrderBy = fmt.Sprintf("ORDER BY created_at %s, LOWER(name) ASC", d)
	default:
		orderBy = fmt.Sprintf("ORDER BY LOWER(MIN(%s)) %s", artistExpr, d)
		outerOrderBy = fmt.Sprintf("ORDER BY LOWER(name) %s", d)
	}
	var querySQL string
	if ksSQL, ksArgs, ok := artistSummaryKeyset(q.Sort, d, q.Cursor, len(args)+1); ok {
		args = append(args, ksArgs...)
		args = append(args, limit+1)
		querySQL = fmt.Sprintf(`
			WITH grouped AS (
				SELECT MIN(%s) AS name,
				       COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title)) AS album_count,
				       COUNT(*) AS track_count,
				       MAX(lt.created_at) AS created_at,
				       MAX(COALESCE(m.ctime, lt.created_at)) AS ctime
				%s
				%s
				GROUP BY LOWER(%s)
			), counted AS (
				SELECT COUNT(*) AS total_count FROM grouped
			)
			SELECT g.name, g.album_count, g.track_count, g.created_at, g.ctime, c.total_count
			FROM grouped g, counted c
			WHERE %s
			%s
			LIMIT $%d`,
			artistExpr, trackFromJoin, whereSQL, artistExpr, ksSQL, outerOrderBy, len(args))
	} else {
		args = append(args, limit+1, offset)
		querySQL = fmt.Sprintf(`
			SELECT MIN(%s) AS name,
			       COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title)) AS album_count,
			       COUNT(*) AS track_count,
			       MAX(lt.created_at) AS created_at,
			       MAX(COALESCE(m.ctime, lt.created_at)) AS ctime,
			       COUNT(*) OVER() AS total_count
			%s
			%s
			GROUP BY LOWER(%s)
			%s
			LIMIT $%d OFFSET $%d`,
			artistExpr, trackFromJoin, whereSQL, artistExpr, orderBy, len(args)-1, len(args))
	}
	rows, err := r.db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage: %w", err)
	}
	defer rows.Close()
	var out []ArtistPageRow
	var total int
	for rows.Next() {
		var row ArtistPageRow
		if err := rows.Scan(&row.Name, &row.AlbumCount, &row.TrackCount, &row.CreatedAt, &row.Ctime, &total); err != nil {
			return nil, 0, "", fmt.Errorf("ListArtistsPage scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage rows: %w", err)
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		nextCursor = nextArtistSummaryCursor(q.Sort, out[len(out)-1])
	}
	return out, total, nextCursor, nil
}

func artistSummaryKeyset(sortCol, dir, cursor string, argOffset int) (condSQL string, args []any, ok bool) {
	parts, decOK := decodeKeysetCursor(cursor, 2)
	if !decOK {
		return "", nil, false
	}
	op := ">"
	if dir == "DESC" {
		op = "<"
	}
	p1 := fmt.Sprintf("$%d", argOffset)
	p2 := fmt.Sprintf("$%d", argOffset+1)
	switch sortCol {
	case "ctime":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(ctime %s %s OR (ctime = %s AND LOWER(name) > %s))", op, p1, p1, p2), []any{t, parts[1]}, true
	case "last_added":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(created_at %s %s OR (created_at = %s AND LOWER(name) > %s))", op, p1, p1, p2), []any{t, parts[1]}, true
	default:
		return fmt.Sprintf("LOWER(name) %s %s", op, p1), []any{parts[0]}, true
	}
}

func nextArtistSummaryCursor(sortCol string, row ArtistPageRow) string {
	switch sortCol {
	case "ctime":
		return encodeKeysetCursor(row.Ctime.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Name))
	case "last_added":
		return encodeKeysetCursor(row.CreatedAt.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Name))
	default:
		return encodeKeysetCursor(strings.ToLower(row.Name), "")
	}
}

func (r *pgTrackRepo) listArtistsFromSummaryWithCursor(ctx context.Context, q ArtistPageQuery, dir string, limit, offset int) ([]ArtistPageRow, int, string, error) {
	var conds []string
	var args []any
	trimmed := strings.TrimSpace(q.Query)
	if trimmed != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		pat := "%" + esc.Replace(strings.ToLower(trimmed)) + "%"
		args = append(args, pat)
		conds = append(conds, `LOWER(name) LIKE $1 ESCAPE '\'`)
	}
	total := q.KnownTotal
	if len(conds) > 0 || total <= 0 {
		whereCount := ""
		if len(conds) > 0 {
			whereCount = "WHERE " + strings.Join(conds, " AND ")
		}
		if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM library_artist_summaries "+whereCount, args...).Scan(&total); err != nil {
			return nil, 0, "", fmt.Errorf("ListArtistsPage summary count: %w", err)
		}
	}
	var orderBy string
	switch q.Sort {
	case "ctime":
		orderBy = fmt.Sprintf("ORDER BY ctime %s, LOWER(name) ASC", dir)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY created_at %s, LOWER(name) ASC", dir)
	default:
		orderBy = fmt.Sprintf("ORDER BY LOWER(name) %s", dir)
	}
	if trimmed != "" && total == 0 && q.Cursor == "" {
		return r.listArtistsFromSummaryFiltered(ctx, q.Sort, trimmed, orderBy, limit, offset)
	}
	var limitSQL string
	pageArgs := append([]any{}, args...)
	if ksSQL, ksArgs, ok := artistSummaryKeyset(q.Sort, dir, q.Cursor, len(pageArgs)+1); ok {
		conds = append(conds, ksSQL)
		pageArgs = append(pageArgs, ksArgs...)
		pageArgs = append(pageArgs, limit+1)
		limitSQL = fmt.Sprintf("LIMIT $%d", len(pageArgs))
	} else {
		pageArgs = append(pageArgs, limit+1, offset)
		limitSQL = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(pageArgs)-1, len(pageArgs))
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = "WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT name, album_count, track_count, created_at, ctime
		FROM library_artist_summaries
		%s
		%s
		%s`, whereSQL, orderBy, limitSQL), pageArgs...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage summary: %w", err)
	}
	defer rows.Close()
	var out []ArtistPageRow
	for rows.Next() {
		var row ArtistPageRow
		if err := rows.Scan(&row.Name, &row.AlbumCount, &row.TrackCount, &row.CreatedAt, &row.Ctime); err != nil {
			return nil, 0, "", fmt.Errorf("ListArtistsPage summary scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage summary rows: %w", err)
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		nextCursor = nextArtistSummaryCursor(q.Sort, out[len(out)-1])
	}
	return out, total, nextCursor, nil
}

func (r *pgTrackRepo) listArtistsFromSummaryFiltered(ctx context.Context, sortCol, query, orderBy string, limit, offset int) ([]ArtistPageRow, int, string, error) {
	qFold := domain.FoldSearchText(query)
	qLow := strings.ToLower(query)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT name, album_count, track_count, created_at, ctime
		FROM library_artist_summaries
		%s`, orderBy))
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage summary filtered: %w", err)
	}
	defer rows.Close()
	var matched []ArtistPageRow
	for rows.Next() {
		var row ArtistPageRow
		if err := rows.Scan(&row.Name, &row.AlbumCount, &row.TrackCount, &row.CreatedAt, &row.Ctime); err != nil {
			return nil, 0, "", fmt.Errorf("ListArtistsPage summary scan: %w", err)
		}
		if (qFold != "" && strings.Contains(domain.FoldSearchText(row.Name), qFold)) ||
			strings.Contains(strings.ToLower(row.Name), qLow) {
			matched = append(matched, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListArtistsPage summary rows: %w", err)
	}
	total := len(matched)
	if offset >= total {
		return nil, total, "", nil
	}
	end := min(offset+limit, total)
	page := matched[offset:end]
	var nextCursor string
	if end < total && len(page) > 0 {
		nextCursor = nextArtistSummaryCursor(sortCol, page[len(page)-1])
	}
	return page, total, nextCursor, nil
}

func (r *pgTrackRepo) ListGenresPage(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, error) {
	rows, total, _, err := r.ListGenresPageWithCursor(ctx, q)
	return rows, total, err
}

func genreKeysetParts(cursor string) (int, string, string, bool) {
	parts, ok := decodeKeysetCursor(cursor, 3)
	if !ok {
		parts2, ok2 := decodeKeysetCursor(cursor, 2)
		if !ok2 {
			return 0, "", "", false
		}
		parts = []string{parts2[0], parts2[1], ""}
	}
	cnt, err := strconv.Atoi(parts[0])
	if err != nil || cnt < 0 {
		return 0, "", "", false
	}
	return cnt, parts[1], parts[2], true
}

func (r *pgTrackRepo) listGenresFromSummaryWithCursor(ctx context.Context, q GenrePageQuery, limit, offset int) ([]GenrePageRow, int, string, error) {
	total := q.KnownTotal
	if total <= 0 {
		if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_genre_summaries`).Scan(&total); err != nil {
			return nil, 0, "", fmt.Errorf("ListGenresPage summary count: %w", err)
		}
	}
	var (
		rows *sql.Rows
		err  error
	)
	if cnt, lowerName, rawName, ok := genreKeysetParts(q.Cursor); ok {
		rows, err = r.db.QueryContext(ctx, `
			SELECT name, album_count, track_count
			FROM library_genre_summaries
			WHERE (track_count < $1 OR (track_count = $1 AND (LOWER(name) > $2 OR (LOWER(name) = $2 AND name > $3))))
			ORDER BY track_count DESC, LOWER(name) ASC, name ASC
			LIMIT $4`, cnt, lowerName, rawName, limit+1)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT name, album_count, track_count
			FROM library_genre_summaries
			ORDER BY track_count DESC, LOWER(name) ASC, name ASC
			LIMIT $1 OFFSET $2`, limit+1, offset)
	}
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListGenresPage summary: %w", err)
	}
	defer rows.Close()
	var out []GenrePageRow
	for rows.Next() {
		var row GenrePageRow
		if err := rows.Scan(&row.Name, &row.AlbumCount, &row.TrackCount); err != nil {
			return nil, 0, "", fmt.Errorf("ListGenresPage summary scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListGenresPage summary rows: %w", err)
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeKeysetCursor(strconv.Itoa(last.TrackCount), strings.ToLower(last.Name), last.Name)
	}
	return out, total, nextCursor, nil
}

func (r *pgTrackRepo) ListGenresPageWithCursor(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, string, error) {
	if r.db == nil {
		return nil, 0, "", nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := max(0, q.Offset)
	if strings.TrimSpace(q.Query) == "" && !q.Starred && !q.StarredCutoff {
		return r.listGenresFromSummaryWithCursor(ctx, q, limit, offset)
	}
	whereSQL, args := buildTrackPageWhere(TrackPageQuery{
		Query:         q.Query,
		Starred:       q.Starred,
		StarredCutoff: q.StarredCutoff,
	})
	if whereSQL == "" {
		whereSQL = "WHERE m.genres <> '' AND TRIM(g) <> ''"
	} else {
		whereSQL += " AND m.genres <> '' AND TRIM(g) <> ''"
	}
	havingSQL := ""
	var limitSQL string
	if cnt, lowerName, rawName, ok := genreKeysetParts(q.Cursor); ok {
		p1 := len(args) + 1
		p2 := len(args) + 2
		p3 := len(args) + 3
		p4 := len(args) + 4
		havingSQL = fmt.Sprintf("HAVING (COUNT(*) < $%d OR (COUNT(*) = $%d AND (LOWER(TRIM(g)) > $%d OR (LOWER(TRIM(g)) = $%d AND TRIM(g) > $%d))))", p1, p1, p2, p2, p3)
		args = append(args, cnt, lowerName, rawName, limit+1)
		limitSQL = fmt.Sprintf("LIMIT $%d", p4)
	} else {
		args = append(args, limit+1, offset)
		limitSQL = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	querySQL := fmt.Sprintf(`
		SELECT TRIM(g) AS name,
		       COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title)) AS album_count,
		       COUNT(*) AS track_count,
		       COUNT(*) OVER() AS total_count
		FROM library_tracks lt
		JOIN library_track_meta m ON m.path = lt.path
		CROSS JOIN LATERAL string_to_table(replace(m.genres, ';', ','), ',') AS g
		%s
		GROUP BY TRIM(g)
		%s
		ORDER BY track_count DESC, LOWER(TRIM(g)) ASC, TRIM(g) ASC
		%s`,
		whereSQL, havingSQL, limitSQL)
	rows, err := r.db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListGenresPage: %w", err)
	}
	defer rows.Close()
	var out []GenrePageRow
	var total int
	for rows.Next() {
		var row GenrePageRow
		if err := rows.Scan(&row.Name, &row.AlbumCount, &row.TrackCount, &total); err != nil {
			return nil, 0, "", fmt.Errorf("ListGenresPage scan: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, "", fmt.Errorf("ListGenresPage rows: %w", err)
	}
	if q.Query == "" && q.KnownTotal > 0 && strings.TrimSpace(q.Cursor) != "" {
		total = q.KnownTotal
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeKeysetCursor(strconv.Itoa(last.TrackCount), strings.ToLower(last.Name), last.Name)
	}
	return out, total, nextCursor, nil
}
