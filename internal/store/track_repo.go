package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

// LibraryTrackRow represents a joined library_tracks + library_track_meta record.
type LibraryTrackRow struct {
	ID               int64
	Path             string
	ReleaseMBID      string
	RecordingMBID    string
	ArtistCredit     string
	AlbumTitle       string
	TrackTitle       string
	DiscNumber       int
	TrackNumber      int
	DurationMS       int
	ReadOnly         bool
	IgnoreCutoff     bool
	IgnoreMBMatching bool
	Starred          bool
	LyricStatus      string
	LyricCheckedAt   *time.Time
	SearchNorm       string
	CreatedAt        time.Time

	// From library_track_meta
	Format           string
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	SizeBytes        int64
	Genres           string
	ReleaseGroupMBID string
	ReleaseTrackMBID string
	AlbumArtist      string
	Year             int
	Ctime            time.Time
}

// TrackMetaRow represents a row in library_track_meta.
type TrackMetaRow struct {
	Path             string
	Format           string
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	SizeBytes        int64
	Genres           string
	ReleaseGroupMBID string
	ReleaseTrackMBID string
	AlbumArtist      string
	Year             int
	Ctime            time.Time
}

// StatsSummaryRow holds aggregate library statistics computed in SQL.
type StatsSummaryRow struct {
	TotalTracks    int
	TotalAlbums    int
	TotalArtists   int
	TotalBytes     int64
	TotalDuration  int64
	LosslessTracks int
	LossyTracks    int
	SyncedLyrics   int
	PlainLyrics    int
	StarredTracks  int
}

// QualityCountRow holds grouped audio format and quality parameters with track counts.
type QualityCountRow struct {
	Format      string
	BitrateKbps int
	BitDepth    int
	SampleRate  int
	Count       int
}

// TrackQualityRow represents quality metadata for a tracked library file.
type TrackQualityRow struct {
	Path         string
	BitrateKbps  int
	BitDepth     int
	SampleRate   int
	IgnoreCutoff bool
}

// ScannedTrackInput carries filesystem-scanned track metadata for batch persistence.
type ScannedTrackInput struct {
	Path             string
	ReleaseMBID      string
	RecordingMBID    string
	ArtistCredit     string
	AlbumArtist      string
	AlbumTitle       string
	TrackTitle       string
	DiscNumber       int
	TrackNumber      int
	DurationMS       int
	ReadOnly         bool
	Format           string
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	SizeBytes        int64
	MtimeNs          int64
	Genres           string
	ReleaseGroupMBID string
	ReleaseTrackMBID string
	Year             int
}

// TrackFileSnapshot holds cached file size/mtime and indexed metadata for fast incremental scans.
type TrackFileSnapshot struct {
	Path             string
	SizeBytes        int64
	MtimeNs          int64
	ReleaseMBID      string
	RecordingMBID    string
	ArtistCredit     string
	AlbumArtist      string
	AlbumTitle       string
	TrackTitle       string
	DiscNumber       int
	TrackNumber      int
	DurationMS       int
	ReadOnly         bool
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	Genres           string
	Year             int
	ReleaseGroupMBID string
	ReleaseTrackMBID string
}

// TrackPageQuery defines SQL-pushed filtering, sorting, and pagination for the flat Tracks tab.
type TrackPageQuery struct {
	Query         string
	Root          string
	Genre         string
	MatchStatus   string
	QualityFilter string
	Starred       bool
	StarredCutoff bool
	Sort          string
	Dir           string
	Limit         int
	Offset        int
	Cursor        string
	KnownTotal    int
}

// AlbumPageQuery defines SQL-pushed filtering, sorting, and pagination for the Albums/Overview tabs.
type AlbumPageQuery struct {
	Query         string
	Genre         string
	Starred       bool
	StarredCutoff bool
	GroupByRG     bool
	Sort          string
	Dir           string
	Limit         int
	Offset        int
	Cursor        string
	KnownTotal    int
}

// AlbumPageRow holds an aggregated album row returned by SQL.
type AlbumPageRow struct {
	FirstTrackID     int64
	FirstTrackPath   string
	ReleaseMBID      string
	ReleaseGroupMBID string
	AlbumArtist      string
	Title            string
	Year             int
	TrackCount       int
	DiscCount        int
	ReadOnly         bool
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	CreatedAt        time.Time
	Ctime            time.Time
}

// ArtistPageQuery defines SQL-pushed filtering, sorting, and pagination for the Artists tab.
type ArtistPageQuery struct {
	Query         string
	Genre         string
	Starred       bool
	StarredCutoff bool
	ArtistMode    string
	Sort          string
	Dir           string
	Limit         int
	Offset        int
	Cursor        string
	KnownTotal    int
}

// ArtistPageRow holds an aggregated artist row returned by SQL.
type ArtistPageRow struct {
	Name       string
	AlbumCount int
	TrackCount int
	CreatedAt  time.Time
	Ctime      time.Time
}

// GenrePageQuery defines SQL-pushed filtering and pagination for the Genres tab.
type GenrePageQuery struct {
	Query         string
	Starred       bool
	StarredCutoff bool
	Limit         int
	Offset        int
	Cursor        string
	KnownTotal    int
}

// GenrePageRow holds an aggregated genre row returned by SQL.
type GenrePageRow struct {
	Name       string
	AlbumCount int
	TrackCount int
}

// LibraryStatsSummary holds quick aggregate counts for library tab badges.
type LibraryStatsSummary struct {
	TrackCount  int
	ReadOnlyCnt int
	WritableCnt int
	AlbumCount  int
	ArtistCount int
	GenreCount  int
}

// FolderDirCount summarizes indexed tracks grouped by their parent directory.
type FolderDirCount struct {
	Dir          string
	TrackCount   int
	FirstTrackID int64
	SampleAlbum  string
	SampleArtist string
}

// TrackRepo represents TrackRepo data.
type TrackRepo interface {
	CountTracks(ctx context.Context) (int, error)
	PersistScannedTracks(ctx context.Context, tracks []ScannedTrackInput) error
	PersistScannedTrackMeta(ctx context.Context, tracks []ScannedTrackInput) error
	PruneMissingTracks(ctx context.Context, paths []string) (int64, error)
	PruneMissingTracksForRoot(ctx context.Context, root string, rootPaths []string) (int64, error)
	PruneTracksOutsideRoots(ctx context.Context, roots []string) (int64, error)
	ListTracks(ctx context.Context) ([]LibraryTrackRow, error)
	ListRecentTracks(ctx context.Context, limit int) ([]LibraryTrackRow, error)
	SearchTracks(ctx context.Context, normQuery string) ([]LibraryTrackRow, error)
	ListTracksByArtistNames(ctx context.Context, names []string) ([]LibraryTrackRow, error)
	ListTracksByFolderPrefix(ctx context.Context, prefix string) ([]LibraryTrackRow, error)
	ListTracksByReleaseMBID(ctx context.Context, releaseMBID string) ([]LibraryTrackRow, error)
	ListTracksByReleaseMBIDs(ctx context.Context, releaseMBIDs []string) ([]LibraryTrackRow, error)
	HasTrackByMBID(ctx context.Context, kind, mbid string) (bool, error)
	ListTracksByIDs(ctx context.Context, ids []int64) ([]LibraryTrackRow, error)
	ListTracksByPaths(ctx context.Context, paths []string) ([]LibraryTrackRow, error)
	ListTrackQualityByRecording(ctx context.Context, recordingMBID string) ([]TrackQualityRow, error)
	GetTrackByID(ctx context.Context, id int64) (LibraryTrackRow, bool, error)
	GetTrackByPath(ctx context.Context, path string) (LibraryTrackRow, bool, error)
	GetTrackPathByID(ctx context.Context, id int64) (string, error)
	ListPathsByReleaseMBID(ctx context.Context, releaseMBID string) ([]string, error)
	ListPathsByReleaseGroupMBID(ctx context.Context, releaseGroupMBID string) ([]string, error)
	ListPathsByRecordingMBID(ctx context.Context, recordingMBID string) ([]string, error)
	ListAllOwnedReleaseMBIDs(ctx context.Context) ([]string, error)
	FindOwnedByRecording(ctx context.Context, recordingMBID string) (LibraryTrackRow, bool, error)

	UpdateTrackPath(ctx context.Context, id int64, newPath string) error
	UpdateTrackPathByOldPath(ctx context.Context, oldPath, newPath string) error
	UpdateTrackMetadata(ctx context.Context, id int64, artist, album, title string, disc, track int, releaseMBID, recordingMBID, searchNorm string) error
	UpdateTrackTagsByPath(ctx context.Context, path, title, artist, album string, disc, track int, releaseMBID, recordingMBID string) error
	UpdateTrackPartialTags(ctx context.Context, trackID int64, title, artist, recordingMBID string, trackNum, discNum int) error
	MatchTrackMBIDs(ctx context.Context, trackID int64, recordingMBID, releaseMBID string) error
	UpdateTrackReleaseMBIDByPath(ctx context.Context, path, releaseMBID string) error
	UpdateTrackReleaseAndGroupMBIDByPath(ctx context.Context, path, releaseMBID, releaseGroupMBID string) error
	HasTrackByRecordingOrName(ctx context.Context, recMBID, artist, title string) (bool, error)
	ClearReleaseMBID(ctx context.Context, releaseMBID string) error
	SetTrackCutoffLock(ctx context.Context, id int64, locked bool) error
	UpdateTrackDuration(ctx context.Context, id int64, durationMS int) error
	SetTrackStarred(ctx context.Context, id int64, starred bool) error
	ReplaceStarredTracks(ctx context.Context, starredIDs []int64) error
	MatchStarredTrackIDs(ctx context.Context, paths, basenames, artistTitlePairs []string) ([]int64, error)
	ListWritableTracksMissingLoudness(ctx context.Context) ([]LibraryTrackRow, error)
	UpdateTrackLyrics(ctx context.Context, path, status string, checkedAt time.Time) error
	ListTracksNeedingLyrics(ctx context.Context, retryAfter time.Duration, limit int) ([]LibraryTrackRow, error)
	UpsertTrackLyricsMeta(ctx context.Context, path, lyricTier, provider string, attemptAt *time.Time) error
	ListTracksForLyricsUpgrade(ctx context.Context, cooldown time.Duration, limit int) ([]LibraryTrackRow, error)
	UpdateTrackHealthMeta(ctx context.Context, path string, hasCover *bool, coverCheckedAt *time.Time, probeStatus string, probeCheckedAt *time.Time) error

	DeleteTrackByID(ctx context.Context, id int64) error
	DeleteTrackByPath(ctx context.Context, path string) error
	DeleteTracksByPaths(ctx context.Context, paths []string) error
	DeleteTracksByReleaseMBID(ctx context.Context, releaseMBID string) error

	UpsertTrackMeta(ctx context.Context, meta TrackMetaRow) error
	UpdateTrackMetaPath(ctx context.Context, oldPath, newPath string) error
	DeleteTrackMetaByPaths(ctx context.Context, paths []string) error
	DeleteTrackMetaByReleaseMBID(ctx context.Context, releaseMBID string) error

	CountMissingMBID(ctx context.Context) (int, error)
	GetStatsSummary(ctx context.Context) (StatsSummaryRow, error)
	ListGenreCounts(ctx context.Context) (map[string]int, error)
	ListFormatCounts(ctx context.Context) (map[string]int, error)
	ListQualityCounts(ctx context.Context) ([]QualityCountRow, error)
	ListUpgradeableQualityCounts(ctx context.Context) ([]QualityCountRow, error)
	CountSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool) (int, error)
	ListSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error)
	ListDistinctOwnedReleaseGroupMBIDs(ctx context.Context) (map[string]bool, error)
	ListOwnedAlbumTitlesByArtist(ctx context.Context, artistName string) (map[string]bool, error)
	ListRootCounts(ctx context.Context, roots []string) (map[string]int, error)
	ListFolderDirCounts(ctx context.Context, pathPrefix string) ([]FolderDirCount, error)
	ListTracksWithMissingTags(ctx context.Context, limit int) ([]LibraryTrackRow, error)
	CountTracksWithMissingTags(ctx context.Context) (int, error)
	ListTracksWithMissingTagsPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error)
	ListTracksWithZeroDuration(ctx context.Context, limit int) ([]LibraryTrackRow, error)
	CountTracksWithZeroDuration(ctx context.Context) (int, error)
	ListTracksWithZeroDurationPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error)
	ListTracksMissingReleaseMBID(ctx context.Context, limit int) ([]LibraryTrackRow, error)
	CountTracksMissingReleaseMBID(ctx context.Context) (int, error)
	ListTracksMissingReleaseMBIDPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error)
	ListAlbumDirReps(ctx context.Context) ([]LibraryTrackRow, []int, error)
	CountAlbumsMissingCover(ctx context.Context) (int, error)
	ListAlbumsMissingCoverPage(ctx context.Context, limit, offset int) ([]AlbumPageRow, error)
	SetAlbumCoverPresenceByDirs(ctx context.Context, dirsWithCover []string) error
	ListTracksCandidateCutoff(ctx context.Context, normQuery string, excludeStandardLossless bool) ([]LibraryTrackRow, error)
	ListTracksCandidateCutoffPage(ctx context.Context, normQuery string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error)

	GetLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64) (gainDB, peak string, ok bool)
	PutLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64, gainDB, peak string) error

	GetTrackIDByPath(ctx context.Context, path string) (int64, error)
	UpdateTrackAlbumTitleByPath(ctx context.Context, path, albumTitle string) error
	UpdateTrackDiscNumberByPath(ctx context.Context, path string, discNumber int) error
	UpsertTrackAlbumArtist(ctx context.Context, path, albumArtist string) error
	UpsertTrackArtistMBIDs(ctx context.Context, path, artistMBID, albumArtistMBID string) error
	GetArtistMBIDForTrackPaths(ctx context.Context, paths []string) (string, error)
	UpsertTrackMetaBatchEdit(ctx context.Context, path, albumArtist, genres string, year int) error
	UpsertTrackMetaAudio(ctx context.Context, path string, bps, depth, sr int) error
	UpsertTrackReleaseTrackMBID(ctx context.Context, path, releaseTrackMBID string) error
	UpdateTrackBatchEdit(ctx context.Context, id int64, title, artist, album, releaseMBID string) error
	ClearTrackReleaseMBID(ctx context.Context, id int64) error
	ToggleTrackCutoffLock(ctx context.Context, id int64) (bool, error)
	ToggleTrackIgnoreMBMatching(ctx context.Context, id int64) (bool, error)
	SetTracksIgnoreMBMatching(ctx context.Context, ids []int64, ignore bool) error
	UpdateTrackReplaced(ctx context.Context, id int64, newPath string, durationMS int) error
	ReassignTrackByID(ctx context.Context, id int64, disc, track int, title, recMBID string) error
	UpsertReassignedTrack(ctx context.Context, path, releaseMBID, recMBID, title string, disc, track int) error
	ListTrackFileSnapshots(ctx context.Context) (map[string]TrackFileSnapshot, error)
	ListTracksPage(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, error)
	ListTracksPageWithCursor(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, string, error)
	ListAlbumsPage(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, error)
	ListAlbumsPageWithCursor(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, string, error)
	ListRecentAlbums(ctx context.Context, limit int) ([]AlbumPageRow, error)
	ListArtistsPage(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, error)
	ListArtistsPageWithCursor(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, string, error)
	ListGenresPage(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, error)
	ListGenresPageWithCursor(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, string, error)
	GetLibraryStatsSummary(ctx context.Context) (LibraryStatsSummary, error)
	RefreshLibrarySummaries(ctx context.Context) error
	AnalyzeLibraryTables(ctx context.Context) error
}

type pgTrackRepo struct {
	db           dbConn
	rawDB        *sql.DB
	inTx         *sql.Tx
	librarySeq   *atomic.Uint64
	summarySched *summaryScheduler
}

func (r *pgTrackRepo) bumpSeq() {
	if r != nil && r.librarySeq != nil {
		r.librarySeq.Add(1)
	}
}

func (r *pgTrackRepo) runTx(ctx context.Context, op string, fn func(tx dbConn) error) error {
	if r.inTx != nil {
		return fn(r.inTx)
	}
	return withTx(ctx, r.rawDB, op, func(tx *sql.Tx) error {
		return fn(tx)
	})
}

const trackSelectCols = `
	lt.id, lt.path, COALESCE(lt.release_mbid::text, ''), COALESCE(lt.recording_mbid::text, ''),
	COALESCE(lt.artist_credit, ''), COALESCE(lt.album_title, ''), COALESCE(lt.track_title, ''),
	lt.disc_number, lt.track_number, COALESCE(lt.duration_ms, 0),
	lt.read_only, lt.ignore_cutoff, lt.starred, COALESCE(lt.lyric_status, ''), lt.lyric_checked_at,
	COALESCE(lt.search_norm, ''), lt.created_at,
	COALESCE(m.format, ''), COALESCE(m.bitrate_kbps, 0), COALESCE(m.bit_depth, 0),
	COALESCE(m.sample_rate, 0), COALESCE(m.size_bytes, 0), COALESCE(m.genres, ''),
	COALESCE(m.release_group_mbid, ''), COALESCE(m.release_track_mbid, ''),
	COALESCE(m.album_artist, ''), COALESCE(m.year, 0), COALESCE(m.ctime, lt.created_at), COALESCE(lt.ignore_mb_matching, FALSE)`

const trackFromJoin = `
	FROM library_tracks lt
	LEFT JOIN library_track_meta m ON m.path = lt.path`

func scanTrackRows(rows *sql.Rows) ([]LibraryTrackRow, error) {
	var out []LibraryTrackRow
	for rows.Next() {
		tr, err := scanOneTrack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate library tracks: %w", err)
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func trackScanDests(tr *LibraryTrackRow, lca *sql.NullTime) []any {
	return []any{
		&tr.ID, &tr.Path, &tr.ReleaseMBID, &tr.RecordingMBID,
		&tr.ArtistCredit, &tr.AlbumTitle, &tr.TrackTitle,
		&tr.DiscNumber, &tr.TrackNumber, &tr.DurationMS,
		&tr.ReadOnly, &tr.IgnoreCutoff, &tr.Starred, &tr.LyricStatus, lca,
		&tr.SearchNorm, &tr.CreatedAt,
		&tr.Format, &tr.BitrateKbps, &tr.BitDepth,
		&tr.SampleRate, &tr.SizeBytes, &tr.Genres,
		&tr.ReleaseGroupMBID, &tr.ReleaseTrackMBID,
		&tr.AlbumArtist, &tr.Year, &tr.Ctime, &tr.IgnoreMBMatching,
	}
}

func finalizeScannedTrack(tr *LibraryTrackRow, lca sql.NullTime) {
	if lca.Valid {
		t := lca.Time
		tr.LyricCheckedAt = &t
	}
	tr.ReleaseMBID = domain.NormalizeMBID(tr.ReleaseMBID)
	tr.RecordingMBID = domain.NormalizeMBID(tr.RecordingMBID)
	tr.ReleaseGroupMBID = domain.NormalizeMBID(tr.ReleaseGroupMBID)
	tr.ReleaseTrackMBID = domain.NormalizeMBID(tr.ReleaseTrackMBID)
}

func scanOneTrack(s rowScanner) (LibraryTrackRow, error) {
	var tr LibraryTrackRow
	var lca sql.NullTime
	if err := s.Scan(trackScanDests(&tr, &lca)...); err != nil {
		return LibraryTrackRow{}, err
	}
	finalizeScannedTrack(&tr, lca)
	return tr, nil
}

func (r *pgTrackRepo) queryTracks(ctx context.Context, op, tail string, args ...any) ([]LibraryTrackRow, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+trackSelectCols+trackFromJoin+` `+tail, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close()
	return scanTrackRows(rows)
}

func (r *pgTrackRepo) ListTracks(ctx context.Context) ([]LibraryTrackRow, error) {
	return r.queryTracks(ctx, "list track meta", `ORDER BY lt.id ASC`)
}

func clampPageLimit(limit, def, maxVal int) int {
	if limit <= 0 {
		return def
	}
	if maxVal > 0 && limit > maxVal {
		return maxVal
	}
	return limit
}

func sortDir(dir string) string {
	if strings.EqualFold(dir, "desc") {
		return "DESC"
	}
	return "ASC"
}

func (r *pgTrackRepo) SearchTracks(ctx context.Context, normQuery string) ([]LibraryTrackRow, error) {
	q := strings.TrimSpace(normQuery)
	if q == "" {
		return nil, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(q))
	pat := "%" + escaped + "%"
	return r.queryTracks(ctx, "list track paths", `
		WHERE lt.search_norm LIKE $1 ESCAPE '\'
		   OR LOWER(COALESCE(lt.artist_credit, '')) LIKE $1 ESCAPE '\'
		   OR LOWER(COALESCE(lt.album_title, '')) LIKE $1 ESCAPE '\'
		   OR LOWER(COALESCE(lt.track_title, '')) LIKE $1 ESCAPE '\'
		   OR LOWER(COALESCE(m.album_artist, '')) LIKE $1 ESCAPE '\'
		ORDER BY lt.id ASC
		LIMIT 1000`, pat)
}

func (r *pgTrackRepo) MatchStarredTrackIDs(ctx context.Context, paths, basenames, artistTitlePairs []string) ([]int64, error) {
	if r.db == nil || (len(paths) == 0 && len(basenames) == 0 && len(artistTitlePairs) == 0) {
		return nil, nil
	}
	var conds []string
	var args []any
	if len(paths) > 0 {
		args = append(args, pq.Array(paths))
		conds = append(conds, fmt.Sprintf(`LOWER(path) = ANY($%d)`, len(args)))
	}
	if len(basenames) > 0 {
		args = append(args, pq.Array(basenames))
		conds = append(conds, fmt.Sprintf(`LOWER(regexp_replace(path, '^.*/', '')) = ANY($%d)`, len(args)))
	}
	if len(artistTitlePairs) > 0 {
		args = append(args, pq.Array(artistTitlePairs))
		conds = append(conds, fmt.Sprintf(`(LOWER(COALESCE(artist_credit, '')) || '|' || LOWER(COALESCE(track_title, ''))) = ANY($%d)`, len(args)))
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM library_tracks WHERE `+strings.Join(conds, " OR "), args...)
	if err != nil {
		return nil, fmt.Errorf("match starred tracks: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan starred track id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate starred track ids: %w", err)
	}
	return ids, nil
}

func (r *pgTrackRepo) ListWritableTracksMissingLoudness(ctx context.Context) ([]LibraryTrackRow, error) {
	return r.queryTracks(ctx, "list writable tracks missing loudness", `
		LEFT JOIN loudness_cache lc ON lc.path = lt.path
		WHERE lt.read_only = FALSE
		  AND lt.path <> ''
		  AND (lc.path IS NULL OR (COALESCE(m.size_bytes, 0) > 0 AND lc.size_bytes <> m.size_bytes))
		ORDER BY lt.path ASC`)
}

func (r *pgTrackRepo) ListTracksByArtistNames(ctx context.Context, names []string) ([]LibraryTrackRow, error) {
	if r.db == nil || len(names) == 0 {
		return nil, nil
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	seen := make(map[string]bool, len(names)*2)
	var unionParts []string
	var args []any
	addBranch := func(sqlFmt, pat string) {
		args = append(args, pat)
		unionParts = append(unionParts, fmt.Sprintf(sqlFmt, len(args)))
	}
	for _, raw := range names {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if folded := domain.FoldSearchText(t); folded != "" && !seen["fold:"+folded] {
			seen["fold:"+folded] = true
			addBranch(`SELECT id FROM library_tracks WHERE search_norm LIKE $%d ESCAPE '\'`, "%"+esc.Replace(folded)+"%")
		}
		low := strings.ToLower(t)
		if !seen["low:"+low] {
			seen["low:"+low] = true
			pat := "%" + esc.Replace(low) + "%"
			addBranch(`SELECT id FROM library_tracks WHERE LOWER(artist_credit) LIKE $%d ESCAPE '\'`, pat)
			addBranch(`SELECT lt.id FROM library_tracks lt JOIN library_track_meta m2 ON m2.path = lt.path WHERE LOWER(m2.album_artist) LIKE $%d ESCAPE '\'`, pat)
		}
	}
	if len(unionParts) == 0 {
		return nil, nil
	}
	return r.queryTracks(ctx, "list tracks by artist names", `WHERE lt.id IN (`+strings.Join(unionParts, " UNION ")+`) ORDER BY lt.id ASC`, args...)
}

func (r *pgTrackRepo) ListTracksByFolderPrefix(ctx context.Context, prefix string) ([]LibraryTrackRow, error) {
	if strings.TrimSpace(prefix) == "" {
		return nil, nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	return r.queryTracks(ctx, "list tracks by id", `
		WHERE lt.path LIKE $1 ESCAPE '\'
		ORDER BY lt.path ASC`, escaped+"%")
}

func (r *pgTrackRepo) ListTracksByReleaseMBID(ctx context.Context, releaseMBID string) ([]LibraryTrackRow, error) {
	if !domain.IsValidMBID(releaseMBID) {
		return nil, nil
	}
	return r.queryTracks(ctx, "list tracks by release", `
		WHERE lt.release_mbid = $1::uuid
		ORDER BY lt.disc_number ASC, lt.track_number ASC, lt.id ASC`, domain.NormalizeMBID(releaseMBID))
}

func (r *pgTrackRepo) ListTracksByReleaseMBIDs(ctx context.Context, releaseMBIDs []string) ([]LibraryTrackRow, error) {
	if len(releaseMBIDs) == 0 {
		return nil, nil
	}
	clean := normalizeValidMBIDs(releaseMBIDs)
	if len(clean) == 0 {
		return nil, nil
	}
	return r.queryTracks(ctx, "list tracks by recording", `
		WHERE lt.release_mbid = ANY($1::uuid[])
		ORDER BY lt.disc_number ASC, lt.track_number ASC, lt.id ASC`, pq.Array(clean))
}

func (r *pgTrackRepo) HasTrackByMBID(ctx context.Context, kind, mbid string) (bool, error) {
	if r.db == nil || !domain.IsValidMBID(mbid) {
		return false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	var q string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "recording":
		q = `SELECT EXISTS(SELECT 1 FROM library_tracks WHERE recording_mbid = $1::uuid)`
	case "release_group":
		q = `SELECT EXISTS(
			SELECT 1 FROM library_tracks lt
			LEFT JOIN releases rel ON rel.mbid = lt.release_mbid
			LEFT JOIN library_track_meta m ON m.path = lt.path
			WHERE rel.release_group_mbid = $1::uuid OR m.release_group_mbid = $1
		)`
	default:
		q = `SELECT EXISTS(SELECT 1 FROM library_tracks WHERE release_mbid = $1::uuid)`
	}
	var exists bool
	if err := r.db.QueryRowContext(ctx, q, norm).Scan(&exists); err != nil {
		return false, fmt.Errorf("has track by mbid: %w", err)
	}
	return exists, nil
}

func (r *pgTrackRepo) ListTracksByIDs(ctx context.Context, ids []int64) ([]LibraryTrackRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return r.queryTracks(ctx, "list tracks by artist", `
		WHERE lt.id = ANY($1)
		ORDER BY lt.id ASC`, pq.Array(ids))
}

func (r *pgTrackRepo) ListTracksByPaths(ctx context.Context, paths []string) ([]LibraryTrackRow, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return r.queryTracks(ctx, "search tracks", `WHERE lt.path = ANY($1)`, pq.Array(paths))
}

func (r *pgTrackRepo) ListTrackQualityByRecording(ctx context.Context, recordingMBID string) ([]TrackQualityRow, error) {
	if r.db == nil || !domain.IsValidMBID(recordingMBID) {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT lt.path, COALESCE(m.bitrate_kbps, 0), COALESCE(m.bit_depth, 0), COALESCE(m.sample_rate, 0), lt.ignore_cutoff
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		WHERE lt.recording_mbid = $1::uuid`, domain.NormalizeMBID(recordingMBID))
	if err != nil {
		return nil, fmt.Errorf("ListTrackQualityByRecording: %w", err)
	}
	defer rows.Close()
	var out []TrackQualityRow
	for rows.Next() {
		var row TrackQualityRow
		if rows.Scan(&row.Path, &row.BitrateKbps, &row.BitDepth, &row.SampleRate, &row.IgnoreCutoff) == nil && row.Path != "" {
			out = append(out, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tracks by release: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) GetTrackByID(ctx context.Context, id int64) (LibraryTrackRow, bool, error) {
	if r.db == nil || id <= 0 {
		return LibraryTrackRow{}, false, nil
	}
	tr, err := scanOneTrack(r.db.QueryRowContext(ctx, `SELECT `+trackSelectCols+trackFromJoin+` WHERE lt.id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryTrackRow{}, false, nil
	}
	if err != nil {
		return LibraryTrackRow{}, false, err
	}
	return tr, true, nil
}

func (r *pgTrackRepo) GetTrackByPath(ctx context.Context, path string) (LibraryTrackRow, bool, error) {
	if r.db == nil || strings.TrimSpace(path) == "" {
		return LibraryTrackRow{}, false, nil
	}
	tr, err := scanOneTrack(r.db.QueryRowContext(ctx, `SELECT `+trackSelectCols+trackFromJoin+` WHERE lt.path = $1`, path))
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryTrackRow{}, false, nil
	}
	if err != nil {
		return LibraryTrackRow{}, false, err
	}
	return tr, true, nil
}

func (r *pgTrackRepo) GetTrackPathByID(ctx context.Context, id int64) (string, error) {
	if r.db == nil {
		return "", sql.ErrConnDone
	}
	var p string
	err := r.db.QueryRowContext(ctx, `SELECT path FROM library_tracks WHERE id = $1`, id).Scan(&p)
	if err != nil {
		return p, fmt.Errorf("get track quality: %w", err)
	}
	return p, nil
}

func (r *pgTrackRepo) queryStringCol(ctx context.Context, op, query string, normMBID bool, args ...any) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var val string
		if rows.Scan(&val) == nil && val != "" {
			if normMBID {
				val = domain.NormalizeMBID(val)
			}
			out = append(out, val)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s: %w", op, err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListPathsByReleaseMBID(ctx context.Context, releaseMBID string) ([]string, error) {
	if r.db == nil || !domain.IsValidMBID(releaseMBID) {
		return nil, nil
	}
	return r.queryStringCol(ctx, "ListPathsByReleaseMBID", `SELECT path FROM library_tracks WHERE release_mbid = $1::uuid`, false, domain.NormalizeMBID(releaseMBID))
}

func (r *pgTrackRepo) ListPathsByReleaseGroupMBID(ctx context.Context, releaseGroupMBID string) ([]string, error) {
	if r.db == nil || !domain.IsValidMBID(releaseGroupMBID) {
		return nil, nil
	}
	norm := domain.NormalizeMBID(releaseGroupMBID)
	return r.queryStringCol(ctx, "ListPathsByReleaseGroupMBID", `
		SELECT lt.path
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		LEFT JOIN releases rel ON rel.mbid = lt.release_mbid
		WHERE m.release_group_mbid = $1 OR rel.release_group_mbid = $1::uuid`, false, norm)
}

func (r *pgTrackRepo) ListPathsByRecordingMBID(ctx context.Context, recordingMBID string) ([]string, error) {
	if r.db == nil || !domain.IsValidMBID(recordingMBID) {
		return nil, nil
	}
	return r.queryStringCol(ctx, "ListPathsByRecordingMBID", `SELECT path FROM library_tracks WHERE recording_mbid = $1::uuid`, false, domain.NormalizeMBID(recordingMBID))
}

func (r *pgTrackRepo) ListAllOwnedReleaseMBIDs(ctx context.Context) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	return r.queryStringCol(ctx, "ListAllOwnedReleaseMBIDs", `SELECT DISTINCT release_mbid::text FROM library_tracks WHERE release_mbid IS NOT NULL`, true)
}

func (r *pgTrackRepo) FindOwnedByRecording(ctx context.Context, recordingMBID string) (LibraryTrackRow, bool, error) {
	if r.db == nil || !domain.IsValidMBID(recordingMBID) {
		return LibraryTrackRow{}, false, nil
	}
	tr, err := scanOneTrack(r.db.QueryRowContext(ctx, `
		SELECT `+trackSelectCols+trackFromJoin+`
		WHERE lt.recording_mbid = $1::uuid
		ORDER BY lt.id ASC
		LIMIT 1`, domain.NormalizeMBID(recordingMBID)))
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryTrackRow{}, false, nil
	}
	if err != nil {
		return LibraryTrackRow{}, false, err
	}
	return tr, true, nil
}

func (r *pgTrackRepo) HasTrackByRecordingOrName(ctx context.Context, recMBID, artist, title string) (bool, error) {
	if r.db == nil {
		return false, nil
	}
	var exists bool
	if recMBID != "" {
		if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM library_tracks WHERE recording_mbid = $1::uuid)`, recMBID).Scan(&exists); err == nil && exists {
			return true, nil
		}
	}
	if artist != "" && title != "" {
		if err := r.db.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM library_tracks
				WHERE LOWER(COALESCE(artist_credit, '')) = LOWER($1)
				  AND LOWER(COALESCE(track_title, '')) = LOWER($2)
			)`, artist, title).Scan(&exists); err == nil && exists {
			return true, nil
		}
	}
	return false, nil
}

func (r *pgTrackRepo) ListRecentTracks(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 1000
	}
	return r.queryTracks(ctx, "ListRecentTracks", `ORDER BY lt.id DESC LIMIT $1`, limit)
}

func (r *pgTrackRepo) ListTracksNeedingLyrics(ctx context.Context, retryAfter time.Duration, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-retryAfter)
	return r.queryTracks(ctx, "ListTracksNeedingLyrics", `
		WHERE lt.read_only = FALSE
		  AND (lt.lyric_status IS NULL OR (lt.lyric_status = 'not_found' AND (lt.lyric_checked_at IS NULL OR lt.lyric_checked_at < $1)))
		ORDER BY lt.id ASC
		LIMIT $2`, cutoff, limit)
}

func (r *pgTrackRepo) ListTracksForLyricsUpgrade(ctx context.Context, cooldown time.Duration, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	cutoff := time.Now().UTC().Add(-cooldown)
	return r.queryTracks(ctx, "ListTracksForLyricsUpgrade", `
		LEFT JOIN track_lyrics_meta tlm ON tlm.path = lt.path
		WHERE lt.read_only = FALSE
		  AND (tlm.lyric_tier IS NULL OR tlm.lyric_tier IN ('none', 'plain', 'synced'))
		  AND (tlm.last_upgrade_attempt_at IS NULL OR tlm.last_upgrade_attempt_at < $1)
		ORDER BY lt.id ASC
		LIMIT $2`, cutoff, limit)
}

func (r *pgTrackRepo) CountMissingMBID(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks WHERE (release_mbid IS NULL OR recording_mbid IS NULL) AND ignore_mb_matching = FALSE`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count tracks: %w", err)
	}
	return n, nil
}

func (r *pgTrackRepo) GetStatsSummary(ctx context.Context) (StatsSummaryRow, error) {
	if r.db == nil {
		return StatsSummaryRow{}, nil
	}
	var out StatsSummaryRow
	var albCnt, artCnt int64
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_album_summaries`).Scan(&albCnt)
	_ = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_artist_summaries`).Scan(&artCnt)
	if albCnt > 0 && artCnt > 0 {
		err := r.db.QueryRowContext(ctx, `
			SELECT total_tracks, total_bytes, total_duration_ms,
			       lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks
			FROM library_stats_rollup
			WHERE id = 1`).
			Scan(&out.TotalTracks, &out.TotalBytes, &out.TotalDuration,
				&out.LosslessTracks, &out.LossyTracks, &out.SyncedLyrics, &out.PlainLyrics, &out.StarredTracks)
		if err == nil {
			out.TotalAlbums = int(albCnt)
			out.TotalArtists = int(artCnt)
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return out, fmt.Errorf("get stats summary rollup: %w", err)
		}
	}
	err := r.db.QueryRowContext(ctx, `
		WITH base AS (
			SELECT
				COUNT(*) AS total_tracks,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0) AS total_bytes,
				COALESCE(SUM(COALESCE(lt.duration_ms, 0)), 0) AS total_duration_ms,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac')) AS lossless_tracks,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) NOT IN ('', 'flac', 'wav', 'alac')) AS lossy_tracks,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'synced') AS synced_lyrics,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'plain') AS plain_lyrics,
				COUNT(*) FILTER (WHERE lt.starred = TRUE) AS starred_tracks
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
		),
		albums AS (
			SELECT COUNT(*) AS total_albums FROM (
				SELECT 1
				FROM library_tracks lt
				GROUP BY COALESCE(lt.release_mbid::text, COALESCE(NULLIF(lt.album_title, ''), lt.path))
			) a
		),
		artists AS (
			SELECT COUNT(*) AS total_artists FROM (
				SELECT 1
				FROM library_tracks lt
				LEFT JOIN library_track_meta m ON m.path = lt.path
				GROUP BY LOWER(COALESCE(NULLIF(m.album_artist, ''), COALESCE(NULLIF(lt.artist_credit, ''), 'Unknown Artist')))
			) ar
		)
		SELECT b.total_tracks, a.total_albums, ar.total_artists,
		       b.total_bytes, b.total_duration_ms, b.lossless_tracks,
		       b.lossy_tracks, b.synced_lyrics, b.plain_lyrics, b.starred_tracks
		FROM base b, albums a, artists ar`).
		Scan(&out.TotalTracks, &out.TotalAlbums, &out.TotalArtists, &out.TotalBytes, &out.TotalDuration,
			&out.LosslessTracks, &out.LossyTracks, &out.SyncedLyrics, &out.PlainLyrics, &out.StarredTracks)
	if err != nil {
		return out, fmt.Errorf("get stats summary: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListGenreCounts(ctx context.Context) (map[string]int, error) {
	out := make(map[string]int)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT name, track_count FROM library_genre_summaries`)
	if err != nil {
		return out, fmt.Errorf("ListGenreCounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var genre string
		var cnt int
		if rows.Scan(&genre, &cnt) == nil && genre != "" {
			out[genre] += cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate track rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListFormatCounts(ctx context.Context) (map[string]int, error) {
	out := make(map[string]int)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(format, ''), 'unknown'), SUM(track_count)::int
		FROM library_quality_summaries
		GROUP BY 1`)
	if err != nil {
		return out, fmt.Errorf("ListFormatCounts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		var cnt int
		if rows.Scan(&f, &cnt) == nil && f != "" {
			out[f] = cnt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quality rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListQualityCounts(ctx context.Context) ([]QualityCountRow, error) {
	return r.listQualityCounts(ctx, false)
}

func (r *pgTrackRepo) ListUpgradeableQualityCounts(ctx context.Context) ([]QualityCountRow, error) {
	return r.listQualityCounts(ctx, true)
}

func (r *pgTrackRepo) listQualityCounts(ctx context.Context, onlyUpgradeable bool) ([]QualityCountRow, error) {
	if r.db == nil {
		return nil, nil
	}
	where := ""
	if onlyUpgradeable {
		where = "WHERE NOT ignore_cutoff"
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT format, bitrate_kbps, bit_depth, sample_rate, SUM(track_count)::int
		FROM library_quality_summaries
		`+where+`
		GROUP BY 1, 2, 3, 4`)
	if err != nil {
		return nil, fmt.Errorf("ListQualityCounts: %w", err)
	}
	defer rows.Close()
	var out []QualityCountRow
	for rows.Next() {
		var row QualityCountRow
		if rows.Scan(&row.Format, &row.BitrateKbps, &row.BitDepth, &row.SampleRate, &row.Count) == nil {
			out = append(out, row)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quality counts: %w", err)
	}
	return out, nil
}

func smartViewWhereClause(smartView string, excludeStandardLossless bool) string {
	switch strings.ToLower(strings.TrimSpace(smartView)) {
	case "lossless":
		return `WHERE (LOWER(COALESCE(NULLIF(m.format, ''), '')) IN ('flac','alac','wav','aiff','aif','wv','ape','dsf','dff') OR LOWER(lt.path) LIKE '%.flac' OR LOWER(lt.path) LIKE '%.wav' OR LOWER(lt.path) LIKE '%.alac' OR LOWER(lt.path) LIKE '%.aiff' OR LOWER(lt.path) LIKE '%.aif' OR LOWER(lt.path) LIKE '%.wv' OR LOWER(lt.path) LIKE '%.ape' OR LOWER(lt.path) LIKE '%.dsf' OR LOWER(lt.path) LIKE '%.dff')`
	case "missing_lyrics":
		return `WHERE COALESCE(lt.lyric_status, '') IN ('', 'not_found')`
	case "missing_mbid":
		return `WHERE lt.ignore_mb_matching = FALSE AND (COALESCE(lt.release_mbid::text, '') = '' OR COALESCE(lt.recording_mbid::text, '') = '')`
	case "read_only":
		return `WHERE lt.read_only = TRUE`
	case "below_cutoff":
		if excludeStandardLossless {
			return `WHERE lt.ignore_cutoff = FALSE AND NOT ((LOWER(lt.path) LIKE '%.flac' OR LOWER(lt.path) LIKE '%.wav' OR LOWER(lt.path) LIKE '%.alac' OR LOWER(lt.path) LIKE '%.aiff') AND COALESCE(m.bit_depth, 0) IN (0, 16, 24))`
		}
		return `WHERE lt.ignore_cutoff = FALSE`
	default:
		return ""
	}
}

func (r *pgTrackRepo) CountSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	where := smartViewWhereClause(smartView, excludeStandardLossless)
	var cnt int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) `+trackFromJoin+` `+where).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("CountSmartViewTracks(%s): %w", smartView, err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error) {
	if r.db == nil {
		return nil, nil
	}
	where := smartViewWhereClause(smartView, excludeStandardLossless)
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	tail := where + " ORDER BY lt.id DESC LIMIT $1 OFFSET $2"
	return r.queryTracks(ctx, "ListSmartViewTracks", tail, limit, offset)
}

func (r *pgTrackRepo) ListDistinctOwnedReleaseGroupMBIDs(ctx context.Context) (map[string]bool, error) {
	out := make(map[string]bool)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT LOWER(TRIM(release_group_mbid)) FROM library_track_meta WHERE COALESCE(release_group_mbid, '') <> ''`)
	if err != nil {
		return out, fmt.Errorf("ListDistinctOwnedReleaseGroupMBIDs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mbid string
		if rows.Scan(&mbid) == nil {
			if norm := domain.NormalizeMBID(mbid); norm != "" {
				out[norm] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListDistinctOwnedReleaseGroupMBIDs rows: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) ListOwnedAlbumTitlesByArtist(ctx context.Context, artistName string) (map[string]bool, error) {
	out := make(map[string]bool)
	normArt := strings.ToLower(strings.TrimSpace(artistName))
	if r.db == nil || normArt == "" {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT LOWER(TRIM(lt.album_title))
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		WHERE LOWER(TRIM(COALESCE(NULLIF(m.album_artist, ''), lt.artist_credit))) = $1
		  AND COALESCE(lt.album_title, '') <> ''`, normArt)
	if err != nil {
		return out, fmt.Errorf("ListOwnedAlbumTitlesByArtist: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var title string
		if rows.Scan(&title) == nil && title != "" {
			out[title] = true
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("ListDistinctOwnedReleaseGroupMBIDs rows: %w", err)
	}
	return out, nil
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
	args := make([]any, 0, len(clean))
	cases.WriteString("CASE")
	for i, root := range clean {
		n := i + 1
		fmt.Fprintf(&cases, " WHEN lt.path = $%d::text OR starts_with(lt.path, $%d::text || '/') THEN $%d::text", n, n, n)
		args = append(args, root)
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

func (r *pgTrackRepo) ListTracksWithMissingTags(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksWithMissingTagsPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksWithMissingTags(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM library_tracks lt
		WHERE lt.artist_credit IN ('', 'Unknown Artist')
		   OR lt.album_title IN ('', 'Unknown Album')
		   OR lt.track_number <= 0`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks with missing tags: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksWithMissingTagsPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksWithMissingTagsPage", `
		WHERE lt.artist_credit IN ('', 'Unknown Artist')
		   OR lt.album_title IN ('', 'Unknown Album')
		   OR lt.track_number <= 0
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) ListTracksWithZeroDuration(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksWithZeroDurationPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksWithZeroDuration(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path
		WHERE lt.duration_ms IS NULL OR lt.duration_ms <= 0 OR m.probe_status IN ('corrupt', 'unreadable')`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks with zero duration: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksWithZeroDurationPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksWithZeroDurationPage", `
		WHERE lt.duration_ms IS NULL OR lt.duration_ms <= 0 OR m.probe_status IN ('corrupt', 'unreadable')
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) ListTracksMissingReleaseMBID(ctx context.Context, limit int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 200
	}
	return r.ListTracksMissingReleaseMBIDPage(ctx, limit, 0)
}

func (r *pgTrackRepo) CountTracksMissingReleaseMBID(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM library_tracks lt
		WHERE lt.release_mbid IS NULL
		  AND lt.ignore_mb_matching = FALSE`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count tracks missing release mbid: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListTracksMissingReleaseMBIDPage(ctx context.Context, limit, offset int) ([]LibraryTrackRow, error) {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return r.queryTracks(ctx, "ListTracksMissingReleaseMBIDPage", `
		WHERE lt.release_mbid IS NULL
		  AND lt.ignore_mb_matching = FALSE
		ORDER BY lt.id ASC
		LIMIT $1 OFFSET $2`, limit, offset)
}

func (r *pgTrackRepo) CountAlbumsMissingCover(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var cnt int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_album_summaries WHERE has_cover = FALSE`).Scan(&cnt)
	if err != nil {
		return 0, fmt.Errorf("count albums missing cover: %w", err)
	}
	return cnt, nil
}

func (r *pgTrackRepo) ListAlbumsMissingCoverPage(ctx context.Context, limit, offset int) ([]AlbumPageRow, error) {
	if r.db == nil {
		return nil, nil
	}
	limit = clampPageLimit(limit, 50, 500)
	offset = max(0, offset)
	rows, err := r.db.QueryContext(ctx, `
		SELECT first_track_id, first_track_path, release_mbid, release_group_mbid,
		       album_artist, title, year, track_count, disc_count, read_only,
		       bitrate_kbps, bit_depth, sample_rate, created_at, ctime
		FROM library_album_summaries
		WHERE has_cover = FALSE
		ORDER BY LOWER(album_artist) ASC, LOWER(title) ASC
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("ListAlbumsMissingCoverPage: %w", err)
	}
	defer rows.Close()
	out, _, err := scanAlbumPageRows(rows, "ListAlbumsMissingCoverPage", false)
	return out, err
}

func (r *pgTrackRepo) SetAlbumCoverPresenceByDirs(ctx context.Context, dirsWithCover []string) error {
	if r.db == nil {
		return nil
	}
	if len(dirsWithCover) == 0 {
		return nil
	}
	clean := make([]string, 0, len(dirsWithCover))
	for _, d := range dirsWithCover {
		trimmed := strings.TrimRight(strings.TrimSpace(d), "/")
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE library_album_summaries
		SET has_cover = TRUE
		WHERE has_cover = FALSE
		  AND CASE WHEN strpos(first_track_path, '/') > 0 THEN left(first_track_path, length(first_track_path) - strpos(reverse(first_track_path), '/')) ELSE '' END = ANY($1)`,
		pq.Array(clean))
	if err != nil {
		return fmt.Errorf("SetAlbumCoverPresenceByDirs: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) ListAlbumDirReps(ctx context.Context) ([]LibraryTrackRow, []int, error) {
	if r.db == nil {
		return nil, nil, nil
	}
	q := `
		WITH dir_agg AS (
			SELECT CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END AS dir,
			       COUNT(*)::int AS track_count,
			       MIN(lt.id) AS first_id
			FROM library_tracks lt
			GROUP BY 1
		)
		SELECT ` + trackSelectCols + `, d.track_count
		FROM dir_agg d
		JOIN library_tracks lt ON lt.id = d.first_id
		LEFT JOIN library_track_meta m ON m.path = lt.path
		ORDER BY d.dir ASC`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, fmt.Errorf("ListAlbumDirReps: %w", err)
	}
	defer rows.Close()
	var reps []LibraryTrackRow
	var counts []int
	for rows.Next() {
		var tr LibraryTrackRow
		var lca sql.NullTime
		var cnt int
		dests := append(trackScanDests(&tr, &lca), &cnt)
		if err := rows.Scan(dests...); err != nil {
			return nil, nil, fmt.Errorf("scan ListAlbumDirReps: %w", err)
		}
		finalizeScannedTrack(&tr, lca)
		reps = append(reps, tr)
		counts = append(counts, cnt)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate ListAlbumDirReps: %w", err)
	}
	return reps, counts, nil
}

func (r *pgTrackRepo) ListTracksCandidateCutoff(ctx context.Context, normQuery string, excludeStandardLossless bool) ([]LibraryTrackRow, error) {
	return r.ListTracksCandidateCutoffPage(ctx, normQuery, excludeStandardLossless, 0, 0)
}

func (r *pgTrackRepo) ListTracksCandidateCutoffPage(ctx context.Context, normQuery string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error) {
	var conds []string
	var args []any
	conds = append(conds, "lt.ignore_cutoff = FALSE")
	if excludeStandardLossless {
		conds = append(conds, `NOT ((LOWER(lt.path) LIKE '%.flac' OR LOWER(lt.path) LIKE '%.wav' OR LOWER(lt.path) LIKE '%.alac' OR LOWER(lt.path) LIKE '%.aiff') AND COALESCE(m.bit_depth, 0) IN (0, 16, 24))`)
	}
	if q := strings.TrimSpace(normQuery); q != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(q))
		args = append(args, "%"+escaped+"%")
		conds = append(conds, fmt.Sprintf(`lt.search_norm LIKE $%d ESCAPE '\'`, len(args)))
	}
	tail := "WHERE " + strings.Join(conds, " AND ") + " ORDER BY lt.id ASC"
	if limit > 0 {
		if offset < 0 {
			offset = 0
		}
		args = append(args, limit, offset)
		tail += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	}
	return r.queryTracks(ctx, "ListTracksCandidateCutoffPage", tail, args...)
}

func (r *pgTrackRepo) GetLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64) (string, string, bool) {
	if r.db == nil || strings.TrimSpace(path) == "" {
		return "", "", false
	}
	var gainDB, peak string
	err := r.db.QueryRowContext(ctx, `
		SELECT gain_db, peak FROM loudness_cache
		WHERE path = $1 AND size_bytes = $2 AND mtime_ns = $3`,
		path, sizeBytes, mtimeNs).Scan(&gainDB, &peak)
	if err != nil {
		return "", "", false
	}
	return gainDB, peak, gainDB != ""
}

func (r *pgTrackRepo) GetTrackIDByPath(ctx context.Context, path string) (int64, error) {
	if r.db == nil {
		return 0, fmt.Errorf("store is nil")
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `SELECT id FROM library_tracks WHERE path = $1`, path).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("upsert track: %w", err)
	}
	return id, nil
}

func (r *pgTrackRepo) CountTracks(ctx context.Context) (int, error) {
	if r.db == nil {
		return 0, nil
	}
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks`).Scan(&count)
	if err != nil {
		return count, fmt.Errorf("CountTracks: %w", err)
	}
	return count, nil
}

func (r *pgTrackRepo) ListTrackFileSnapshots(ctx context.Context) (map[string]TrackFileSnapshot, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT lt.path, COALESCE(m.size_bytes, 0), COALESCE(m.mtime_ns, 0),
		       COALESCE(lt.release_mbid::text, ''), COALESCE(lt.recording_mbid::text, ''),
		       COALESCE(lt.artist_credit, ''), COALESCE(m.album_artist, ''),
		       COALESCE(lt.album_title, ''), COALESCE(lt.track_title, ''),
		       lt.disc_number, lt.track_number, COALESCE(lt.duration_ms, 0), lt.read_only,
		       COALESCE(m.bitrate_kbps, 0), COALESCE(m.bit_depth, 0), COALESCE(m.sample_rate, 0),
		       COALESCE(m.genres, ''), COALESCE(m.year, 0),
		       COALESCE(m.release_group_mbid, ''), COALESCE(m.release_track_mbid, '')
		FROM library_tracks lt
		LEFT JOIN library_track_meta m ON m.path = lt.path`)
	if err != nil {
		return nil, fmt.Errorf("ListTrackFileSnapshots: %w", err)
	}
	defer rows.Close()
	out := make(map[string]TrackFileSnapshot)
	for rows.Next() {
		var s TrackFileSnapshot
		if err := rows.Scan(
			&s.Path, &s.SizeBytes, &s.MtimeNs,
			&s.ReleaseMBID, &s.RecordingMBID,
			&s.ArtistCredit, &s.AlbumArtist,
			&s.AlbumTitle, &s.TrackTitle,
			&s.DiscNumber, &s.TrackNumber, &s.DurationMS, &s.ReadOnly,
			&s.BitrateKbps, &s.BitDepth, &s.SampleRate,
			&s.Genres, &s.Year, &s.ReleaseGroupMBID, &s.ReleaseTrackMBID,
		); err != nil {
			return nil, fmt.Errorf("scan track file snapshot: %w", err)
		}
		s.ReleaseMBID = domain.NormalizeMBID(s.ReleaseMBID)
		s.RecordingMBID = domain.NormalizeMBID(s.RecordingMBID)
		s.ReleaseGroupMBID = domain.NormalizeMBID(s.ReleaseGroupMBID)
		s.ReleaseTrackMBID = domain.NormalizeMBID(s.ReleaseTrackMBID)
		out[s.Path] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate track file snapshots: %w", err)
	}
	return out, nil
}

func (r *pgTrackRepo) GetLibraryStatsSummary(ctx context.Context) (LibraryStatsSummary, error) {
	if r.db == nil {
		return LibraryStatsSummary{}, nil
	}
	var s LibraryStatsSummary
	err := r.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM library_tracks),
			(SELECT COUNT(*) FROM library_tracks WHERE read_only),
			(SELECT COUNT(*) FROM library_tracks WHERE NOT read_only),
			(SELECT COUNT(*) FROM library_album_summaries),
			(SELECT COUNT(*) FROM library_artist_summaries),
			(SELECT COUNT(*) FROM library_genre_summaries)`).Scan(
		&s.TrackCount, &s.ReadOnlyCnt, &s.WritableCnt, &s.AlbumCount, &s.ArtistCount, &s.GenreCount,
	)
	if err != nil {
		return s, fmt.Errorf("GetLibraryStatsSummary: %w", err)
	}
	return s, nil
}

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
		conds = append(conds, `lt.starred = TRUE AND lt.ignore_cutoff = FALSE`)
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
	case "artist":
		return fmt.Sprintf("ORDER BY LOWER(lt.artist_credit) %s, LOWER(lt.album_title) ASC, lt.disc_number ASC, lt.track_number ASC, lt.id ASC", d)
	case "album":
		return fmt.Sprintf("ORDER BY LOWER(lt.album_title) %s, lt.disc_number ASC, lt.track_number ASC, lt.id ASC", d)
	case "year":
		return fmt.Sprintf("ORDER BY COALESCE(m.year, 0) %s, LOWER(lt.album_title) ASC, lt.track_number ASC", d)
	case "quality":
		return fmt.Sprintf("ORDER BY COALESCE(m.bit_depth, 0) %s, COALESCE(m.sample_rate, 0) %s, COALESCE(m.bitrate_kbps, 0) %s, LOWER(lt.track_title) ASC", d, d, d)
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
	case "artist":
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
	case "artist":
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

	countFrom := "FROM library_tracks lt"
	if strings.Contains(whereSQL, "m.") {
		countFrom = trackFromJoin
	}
	var total int
	if err := r.db.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) %s %s", countFrom, whereSQL), args...).Scan(&total); err != nil {
		return nil, 0, "", fmt.Errorf("ListTracksPage count: %w", err)
	}
	rows, err := r.queryTracks(ctx, "ListTracksPage", fmt.Sprintf("%s %s LIMIT $%d OFFSET $%d", whereSQL, orderSQL, len(args)+1, len(args)+2), append(args, limit, offset)...)
	if err != nil {
		return nil, 0, "", err
	}
	return rows, total, "", nil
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
			WHEN lt.release_mbid IS NOT NULL AND m.release_group_mbid IS NOT NULL THEN 'rg:' || m.release_group_mbid::text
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
	if q.KnownTotal > 0 && strings.TrimSpace(q.Cursor) != "" {
		total = q.KnownTotal
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		nextCursor = nextAlbumSummaryCursor(q.Sort, out[len(out)-1])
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
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", ctimeExpr, d, titleExpr)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", createdExpr, d, titleExpr)
	case "alb_artist":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", artistExpr, d, titleExpr)
	case "year":
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", yearExpr, d, titleExpr)
	default:
		orderBy = fmt.Sprintf("ORDER BY %s %s, %s ASC", titleExpr, d, artistExpr)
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
	case "alb_artist":
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND %s > %s))", artistExpr, op, p1, artistExpr, p1, titleExpr, p2), []any{parts[0], parts[1]}, true
	case "ctime":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND %s > %s))", ctimeExpr, op, p1, ctimeExpr, p1, titleExpr, p2), []any{t, parts[1]}, true
	case "last_added":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND %s > %s))", createdExpr, op, p1, createdExpr, p1, titleExpr, p2), []any{t, parts[1]}, true
	case "year":
		yr, err := strconv.Atoi(parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND %s > %s))", yearExpr, op, p1, yearExpr, p1, titleExpr, p2), []any{yr, parts[1]}, true
	case "", "title":
		return fmt.Sprintf("(%s %s %s OR (%s = %s AND %s > %s))", titleExpr, op, p1, titleExpr, p1, artistExpr, p2), []any{parts[0], parts[1]}, true
	default:
		return "", nil, false
	}
}

func albumSummaryKeyset(sortCol, dir, cursor string, argOffset int) (condSQL string, args []any, ok bool) {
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
	case "alb_artist":
		return fmt.Sprintf("(LOWER(album_artist), LOWER(title)) %s (%s, %s)", op, p1, p2), []any{parts[0], parts[1]}, true
	case "ctime":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(ctime %s %s OR (ctime = %s AND LOWER(title) > %s))", op, p1, p1, p2), []any{t, parts[1]}, true
	case "last_added":
		t, err := time.Parse(time.RFC3339Nano, parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(created_at %s %s OR (created_at = %s AND LOWER(title) > %s))", op, p1, p1, p2), []any{t, parts[1]}, true
	case "year":
		yr, err := strconv.Atoi(parts[0])
		if err != nil {
			return "", nil, false
		}
		return fmt.Sprintf("(year %s %s OR (year = %s AND LOWER(title) > %s))", op, p1, p1, p2), []any{yr, parts[1]}, true
	case "", "title":
		return fmt.Sprintf("(LOWER(title), LOWER(album_artist)) %s (%s, %s)", op, p1, p2), []any{parts[0], parts[1]}, true
	default:
		return "", nil, false
	}
}

func nextAlbumSummaryCursor(sortCol string, row AlbumPageRow) string {
	switch sortCol {
	case "alb_artist":
		return encodeKeysetCursor(strings.ToLower(row.AlbumArtist), strings.ToLower(row.Title))
	case "ctime":
		return encodeKeysetCursor(row.Ctime.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Title))
	case "last_added":
		return encodeKeysetCursor(row.CreatedAt.UTC().Format(time.RFC3339Nano), strings.ToLower(row.Title))
	case "year":
		return encodeKeysetCursor(strconv.Itoa(row.Year), strings.ToLower(row.Title))
	default:
		return encodeKeysetCursor(strings.ToLower(row.Title), strings.ToLower(row.AlbumArtist))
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
		orderBy = fmt.Sprintf("ORDER BY ctime %s, LOWER(title) ASC", dir)
	case "last_added":
		orderBy = fmt.Sprintf("ORDER BY created_at %s, LOWER(title) ASC", dir)
	case "alb_artist":
		orderBy = fmt.Sprintf("ORDER BY LOWER(album_artist) %s, LOWER(title) ASC", dir)
	case "year":
		orderBy = fmt.Sprintf("ORDER BY year %s, LOWER(title) ASC", dir)
	default:
		orderBy = fmt.Sprintf("ORDER BY LOWER(title) %s, LOWER(album_artist) ASC", dir)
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
		       bitrate_kbps, bit_depth, sample_rate, created_at, ctime
		FROM library_album_summaries
		%s
		%s
		%s`, whereSQL, orderBy, limitSQL), pageArgs...)
	if err != nil {
		return nil, 0, "", fmt.Errorf("ListAlbumsPage summary: %w", err)
	}
	defer rows.Close()
	out, _, err := scanAlbumPageRows(rows, "ListAlbumsPage", false)
	if err != nil {
		return nil, 0, "", err
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		nextCursor = nextAlbumSummaryCursor(q.Sort, out[len(out)-1])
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
	if trimmed := strings.TrimSpace(q.Query); trimmed != "" {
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

func (r *pgTrackRepo) ListGenresPage(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, error) {
	rows, total, _, err := r.ListGenresPageWithCursor(ctx, q)
	return rows, total, err
}

func genreKeysetParts(cursor string) (int, string, bool) {
	parts, ok := decodeKeysetCursor(cursor, 2)
	if !ok {
		return 0, "", false
	}
	cnt, err := strconv.Atoi(parts[0])
	if err != nil || cnt < 0 {
		return 0, "", false
	}
	return cnt, parts[1], true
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
	if cnt, name, ok := genreKeysetParts(q.Cursor); ok {
		rows, err = r.db.QueryContext(ctx, `
			SELECT name, album_count, track_count
			FROM library_genre_summaries
			WHERE (track_count < $1 OR (track_count = $1 AND LOWER(name) > $2))
			ORDER BY track_count DESC, LOWER(name) ASC
			LIMIT $3`, cnt, name, limit+1)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT name, album_count, track_count
			FROM library_genre_summaries
			ORDER BY track_count DESC, LOWER(name) ASC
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
		nextCursor = encodeKeysetCursor(strconv.Itoa(last.TrackCount), strings.ToLower(last.Name))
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
	if cnt, name, ok := genreKeysetParts(q.Cursor); ok {
		p1 := len(args) + 1
		p2 := len(args) + 2
		p3 := len(args) + 3
		havingSQL = fmt.Sprintf("HAVING (COUNT(*) < $%d OR (COUNT(*) = $%d AND LOWER(TRIM(g)) > $%d))", p1, p1, p2)
		args = append(args, cnt, name, limit+1)
		limitSQL = fmt.Sprintf("LIMIT $%d", p3)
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
		ORDER BY track_count DESC, LOWER(TRIM(g)) ASC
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
	if q.KnownTotal > 0 && strings.TrimSpace(q.Cursor) != "" {
		total = q.KnownTotal
	}
	var nextCursor string
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		nextCursor = encodeKeysetCursor(strconv.Itoa(last.TrackCount), strings.ToLower(last.Name))
	}
	return out, total, nextCursor, nil
}

func (r *pgTrackRepo) RefreshLibrarySummaries(ctx context.Context) error {
	if r.db == nil {
		return nil
	}
	return r.runTx(ctx, "RefreshLibrarySummaries", func(tx dbConn) error {
		return refreshLibrarySummariesTx(ctx, tx)
	})
}

func (r *pgTrackRepo) refreshSummariesIfStandalone(ctx context.Context) error {
	if r == nil || r.db == nil || r.inTx != nil {
		return nil
	}
	if r.summarySched != nil && r.rawDB != nil {
		var totalTracks int
		if err := r.rawDB.QueryRowContext(ctx, `SELECT COALESCE((SELECT total_tracks FROM library_stats_rollup WHERE id = 1), 0)`).Scan(&totalTracks); err == nil && totalTracks >= 5000 {
			bgRepo := &pgTrackRepo{db: r.rawDB, rawDB: r.rawDB, librarySeq: r.librarySeq}
			baseCtx := context.WithoutCancel(ctx)
			r.summarySched.schedule(func() {
				bgCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
				defer cancel()
				_ = bgRepo.RefreshLibrarySummaries(bgCtx)
			})
			return nil
		}
	}
	return r.RefreshLibrarySummaries(ctx)
}

func loadCoveredAlbumKeys(ctx context.Context, tx dbConn) []string {
	kRows, kErr := tx.QueryContext(ctx, `SELECT album_key FROM library_album_summaries WHERE has_cover = TRUE`)
	if kErr != nil {
		return nil
	}
	defer kRows.Close()
	var coveredKeys []string
	for kRows.Next() {
		var k string
		if kRows.Scan(&k) == nil && k != "" {
			coveredKeys = append(coveredKeys, k)
		}
	}
	if err := kRows.Err(); err != nil {
		return nil
	}
	return coveredKeys
}

func refreshLibrarySummariesTx(ctx context.Context, tx dbConn) error {
	coveredKeys := loadCoveredAlbumKeys(ctx, tx)
	if _, err := tx.ExecContext(ctx, `TRUNCATE library_album_summaries, library_artist_summaries, library_genre_summaries, library_quality_summaries, library_stats_rollup`); err != nil {
		return fmt.Errorf("truncate library summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_album_summaries (
				album_key, first_track_id, first_track_path, release_mbid, release_group_mbid,
				album_artist, title, year, track_count, disc_count, read_only,
				bitrate_kbps, bit_depth, sample_rate, created_at, ctime
			)
			SELECT
				CASE
					WHEN lt.release_mbid IS NOT NULL THEN 'rel:' || lt.release_mbid::text
					ELSE 'dir:' || (CASE WHEN strpos(lt.path, '/') > 0 THEN left(lt.path, length(lt.path) - strpos(reverse(lt.path), '/')) ELSE '' END) || '|' || LOWER(COALESCE(NULLIF(lt.album_title, ''), 'Unknown Album'))
				END AS album_key,
				MIN(lt.id),
				MIN(lt.path),
				COALESCE(MAX(lt.release_mbid::text), ''),
				COALESCE(MAX(m.release_group_mbid), ''),
				COALESCE(NULLIF(MAX(NULLIF(m.album_artist, '')), ''), NULLIF(MAX(lt.artist_credit), ''), 'Unknown Artist'),
				COALESCE(NULLIF(MAX(lt.album_title), ''), 'Unknown Album'),
				COALESCE(MAX(m.year), 0),
				COUNT(*)::int,
				GREATEST(1, COUNT(DISTINCT NULLIF(lt.disc_number, 0)))::int,
				BOOL_AND(lt.read_only),
				COALESCE(MAX(m.bitrate_kbps), 0),
				COALESCE(MAX(m.bit_depth), 0),
				COALESCE(MAX(m.sample_rate), 0),
				MAX(lt.created_at),
				MAX(COALESCE(m.ctime, lt.created_at))
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_album_summaries: %w", err)
	}
	if len(coveredKeys) > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE library_album_summaries SET has_cover = TRUE WHERE album_key = ANY($1)`, pq.Array(coveredKeys)); err != nil {
			return fmt.Errorf("restore album cover presence: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_artist_summaries (artist_key, name, album_count, track_count, created_at, ctime)
			SELECT
				LOWER(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')) AS artist_key,
				MIN(COALESCE(NULLIF(m.album_artist, ''), NULLIF(lt.artist_credit, ''), 'Unknown Artist')),
				COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
				COUNT(*)::int,
				MAX(lt.created_at),
				MAX(COALESCE(m.ctime, lt.created_at))
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_artist_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_genre_summaries (name, album_count, track_count)
			SELECT
				TRIM(g) AS name,
				COUNT(DISTINCT COALESCE(lt.release_mbid::text, lt.album_title))::int,
				COUNT(*)::int
			FROM library_tracks lt
			JOIN library_track_meta m ON m.path = lt.path
			CROSS JOIN LATERAL string_to_table(replace(m.genres, ';', ','), ',') AS g
			WHERE m.genres <> '' AND TRIM(g) <> ''
			GROUP BY 1`); err != nil {
		return fmt.Errorf("refresh library_genre_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_quality_summaries (format, bitrate_kbps, bit_depth, sample_rate, ignore_cutoff, track_count, total_bytes)
			SELECT
				LOWER(COALESCE(NULLIF(m.format, ''), '')),
				COALESCE(m.bitrate_kbps, 0),
				COALESCE(m.bit_depth, 0),
				COALESCE(m.sample_rate, 0),
				COALESCE(lt.ignore_cutoff, FALSE),
				COUNT(*)::int,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path
			GROUP BY 1, 2, 3, 4, 5`); err != nil {
		return fmt.Errorf("refresh library_quality_summaries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
			INSERT INTO library_stats_rollup (
				id, total_tracks, total_bytes, total_duration_ms,
				lossless_tracks, lossy_tracks, synced_lyrics, plain_lyrics, starred_tracks
			)
			SELECT
				1,
				COUNT(*)::int,
				COALESCE(SUM(COALESCE(m.size_bytes, 0)), 0)::bigint,
				COALESCE(SUM(COALESCE(lt.duration_ms, 0)), 0)::bigint,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) IN ('flac', 'wav', 'alac'))::int,
				COUNT(*) FILTER (WHERE LOWER(COALESCE(m.format, '')) NOT IN ('', 'flac', 'wav', 'alac'))::int,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'synced')::int,
				COUNT(*) FILTER (WHERE lt.lyric_status = 'plain')::int,
				COUNT(*) FILTER (WHERE lt.starred = TRUE)::int
			FROM library_tracks lt
			LEFT JOIN library_track_meta m ON m.path = lt.path`); err != nil {
		return fmt.Errorf("refresh library_stats_rollup: %w", err)
	}
	return nil
}

func (r *pgTrackRepo) AnalyzeLibraryTables(ctx context.Context) error {
	if r.db == nil {
		return nil
	}
	if err := r.RefreshLibrarySummaries(ctx); err != nil {
		return err
	}
	for _, tbl := range []string{"library_tracks", "library_track_meta", "releases", "library_album_summaries", "library_artist_summaries", "library_genre_summaries", "library_quality_summaries", "library_stats_rollup"} {
		if _, err := r.db.ExecContext(ctx, `ANALYZE `+tbl); err != nil {
			return fmt.Errorf("analyze %s: %w", tbl, err)
		}
	}
	return nil
}
