package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

func (r *pgTrackRepo) ListTracksByFolderPrefix(ctx context.Context, prefix string) ([]LibraryTrackRow, error) {
	if strings.TrimSpace(prefix) == "" {
		return nil, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	return r.queryTracks(ctx, "list tracks by id", `
		WHERE lt.path LIKE $1 ESCAPE '\'
		ORDER BY lt.path ASC`, escaped+"%")
}

func (r *pgTrackRepo) ListRootCounts(ctx context.Context, roots []string) (map[string]int, error) {
	out := make(map[string]int)
	if r.db == nil {
		return out, nil
	}
	var clean []string
	for _, root := range roots {
		if trimmed := strings.TrimSpace(root); trimmed != "" {
			clean = append(clean, filepath.Clean(trimmed))
		}
	}
	if len(clean) == 0 {
		var total int
		if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks`).Scan(&total); err != nil {
			return out, fmt.Errorf("ListRootCounts: %w", err)
		}
		if total > 0 {
			out["other"] = total
		}
		return out, nil
	}
	sort.Slice(clean, func(i, j int) bool { return len(clean[i]) > len(clean[j]) })
	var cases strings.Builder
	args := make([]any, 0, len(clean)*2)
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	cases.WriteString("CASE")
	for _, root := range clean {
		args = append(args, root, esc.Replace(root+"/")+"%")
		exactIdx := len(args) - 1
		likeIdx := len(args)
		fmt.Fprintf(&cases, " WHEN lt.path = $%d::text OR lt.path LIKE $%d ESCAPE '\\' THEN $%d::text", exactIdx, likeIdx, exactIdx)
	}
	cases.WriteString(" ELSE 'other' END")
	q := fmt.Sprintf("SELECT %s AS root_label, COUNT(*) FROM library_tracks lt GROUP BY 1", cases.String())
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return out, fmt.Errorf("ListRootCounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var label string
		var cnt int
		if rows.Scan(&label, &cnt) == nil && label != "" {
			out[label] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate root counts: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListFolderDirCounts(ctx context.Context, pathPrefix string) ([]FolderDirCount, error) {
	if r.db == nil {
		return nil, nil
	}
	var rows *sql.Rows
	var err error
	prefix := strings.TrimSpace(pathPrefix)
	if prefix == "" {
		rows, err = r.db.QueryContext(ctx, `
			SELECT regexp_replace(lt.path, '/[^/]+$', '') AS dir,
			       COUNT(*) AS track_count,
			       MIN(lt.id) AS first_track_id,
			       COALESCE(MAX(lt.album_title), '') AS sample_album,
			       COALESCE(MAX(lt.artist_credit), '') AS sample_artist
			FROM library_tracks lt
			GROUP BY 1`)
	} else {
		clean := filepath.Clean(prefix)
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
		likePat := esc.Replace(clean) + "/%"
		rows, err = r.db.QueryContext(ctx, `
			SELECT regexp_replace(lt.path, '/[^/]+$', '') AS dir,
			       COUNT(*) AS track_count,
			       MIN(lt.id) AS first_track_id,
			       COALESCE(MAX(lt.album_title), '') AS sample_album,
			       COALESCE(MAX(lt.artist_credit), '') AS sample_artist
			FROM library_tracks lt
			WHERE lt.path LIKE $1 ESCAPE '\'
			GROUP BY 1`, likePat)
	}
	if err != nil {
		return nil, fmt.Errorf("ListFolderDirCounts: %w", err)
	}
	defer rows.Close()
	var out []FolderDirCount
	for rows.Next() {
		var row FolderDirCount
		if sErr := rows.Scan(&row.Dir, &row.TrackCount, &row.FirstTrackID, &row.SampleAlbum, &row.SampleArtist); sErr != nil {
			return nil, fmt.Errorf("scan ListFolderDirCounts: %w", sErr)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ListFolderDirCounts: %w", err)
	}
	return out, nil
}
