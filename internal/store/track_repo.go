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
	DurationMS   int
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
	ShowDismissed bool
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

// TrackReader provides read-only track, path, and ownership lookups.
type TrackReader interface {
	CountTracks(ctx context.Context) (int, error)
	ListRecentTracks(ctx context.Context, limit int) ([]LibraryTrackRow, error)
	SearchTracks(ctx context.Context, normQuery string) ([]LibraryTrackRow, error)
	ListTracksByArtistNames(ctx context.Context, names []string) ([]LibraryTrackRow, error)
	ListTracksByFolderPrefix(ctx context.Context, prefix string) ([]LibraryTrackRow, error)
	ListTracksByReleaseMBID(ctx context.Context, releaseMBID string) ([]LibraryTrackRow, error)
	ListTracksByReleaseMBIDs(ctx context.Context, releaseMBIDs []string) ([]LibraryTrackRow, error)
	HasTrackByMBID(ctx context.Context, kind, mbid string) (bool, error)
	HasTrackByRecordingOrName(ctx context.Context, recMBID, artist, title string) (bool, error)
	ListTracksByIDs(ctx context.Context, ids []int64) ([]LibraryTrackRow, error)
	ListTracksByPaths(ctx context.Context, paths []string) ([]LibraryTrackRow, error)
	ListTrackQualityByRecording(ctx context.Context, recordingMBID string) ([]TrackQualityRow, error)
	GetTrackByID(ctx context.Context, id int64) (LibraryTrackRow, bool, error)
	GetTrackByPath(ctx context.Context, path string) (LibraryTrackRow, bool, error)
	GetTrackPathByID(ctx context.Context, id int64) (string, error)
	GetTrackIDByPath(ctx context.Context, path string) (int64, error)
	ListPathsByReleaseMBID(ctx context.Context, releaseMBID string) ([]string, error)
	ListPathsByReleaseGroupMBID(ctx context.Context, releaseGroupMBID string) ([]string, error)
	ListPathsByRecordingMBID(ctx context.Context, recordingMBID string) ([]string, error)
	ListAllOwnedReleaseMBIDs(ctx context.Context) ([]string, error)
	FindOwnedByRecording(ctx context.Context, recordingMBID string) (LibraryTrackRow, bool, error)
	ListDistinctOwnedReleaseGroupMBIDs(ctx context.Context) (map[string]bool, error)
	ListOwnedAlbumTitlesByArtist(ctx context.Context, artistName string) (map[string]bool, error)
	GetArtistMBIDForTrackPaths(ctx context.Context, paths []string) (string, error)
	ListTrackFileSnapshots(ctx context.Context) (map[string]TrackFileSnapshot, error)
	GetLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64) (gainDB, peak string, ok bool)
}

// TrackWriter provides track, metadata, tag, and starred mutations.
type TrackWriter interface {
	PersistScannedTracks(ctx context.Context, tracks []ScannedTrackInput) error
	PersistScannedTrackMeta(ctx context.Context, tracks []ScannedTrackInput) error
	PruneMissingTracks(ctx context.Context, paths []string) (int64, error)
	PruneMissingTracksForRoot(ctx context.Context, root string, rootPaths []string) (int64, error)
	PruneMissingTracksForRootExcluding(ctx context.Context, root string, rootPaths []string, excludePrefixes []string) (int64, error)
	PruneTracksOutsideRoots(ctx context.Context, roots []string) (int64, error)
	UpdateTrackPath(ctx context.Context, id int64, newPath string) error
	UpdateTrackPathByOldPath(ctx context.Context, oldPath, newPath string) error
	UpdateTrackMetadata(ctx context.Context, id int64, artist, album, title string, disc, track int, releaseMBID, recordingMBID, searchNorm string) error
	UpdateTrackTagsByPath(ctx context.Context, path, title, artist, album string, disc, track int, releaseMBID, recordingMBID string) error
	UpdateTrackPartialTags(ctx context.Context, trackID int64, title, artist, recordingMBID string, trackNum, discNum int) error
	MatchTrackMBIDs(ctx context.Context, trackID int64, recordingMBID, releaseMBID string) error
	UpdateTrackReleaseMBIDByPath(ctx context.Context, path, releaseMBID string) error
	UpdateTrackReleaseAndGroupMBIDByPath(ctx context.Context, path, releaseMBID, releaseGroupMBID string) error
	ClearReleaseMBID(ctx context.Context, releaseMBID string) error
	ClearTrackReleaseMBID(ctx context.Context, id int64) error
	SetTrackCutoffLock(ctx context.Context, id int64, locked bool) error
	ToggleTrackCutoffLock(ctx context.Context, id int64) (bool, error)
	ToggleTrackIgnoreMBMatching(ctx context.Context, id int64) (bool, error)
	SetTracksIgnoreMBMatching(ctx context.Context, ids []int64, ignore bool) error
	UpdateTrackDuration(ctx context.Context, id int64, durationMS int) error
	SetTrackStarred(ctx context.Context, id int64, starred bool) error
	ReplaceStarredTracks(ctx context.Context, starredIDs []int64) error
	MatchStarredTrackIDs(ctx context.Context, paths, basenames, artistTitlePairs []string) ([]int64, error)
	UpdateTrackLyrics(ctx context.Context, path, status string, checkedAt time.Time) error
	UpsertTrackLyricsMeta(ctx context.Context, path, lyricTier, provider string, attemptAt *time.Time) error
	DeleteTrackByID(ctx context.Context, id int64) error
	DeleteTrackByPath(ctx context.Context, path string) error
	DeleteTracksByPaths(ctx context.Context, paths []string) error
	DeleteTracksByReleaseMBID(ctx context.Context, releaseMBID string) error
	UpsertTrackMeta(ctx context.Context, meta TrackMetaRow) error
	UpdateTrackMetaPath(ctx context.Context, oldPath, newPath string) error
	DeleteTrackMetaByPaths(ctx context.Context, paths []string) error
	DeleteTrackMetaByReleaseMBID(ctx context.Context, releaseMBID string) error
	UpdateTrackAlbumTitleByPath(ctx context.Context, path, albumTitle string) error
	UpdateTrackDiscNumberByPath(ctx context.Context, path string, discNumber int) error
	UpsertTrackAlbumArtist(ctx context.Context, path, albumArtist string) error
	UpsertTrackArtistMBIDs(ctx context.Context, path, artistMBID, albumArtistMBID string) error
	FillMissingTrackArtistMBIDs(ctx context.Context, path, artistMBID, albumArtistMBID string) error
	UpsertTrackMetaBatchEdit(ctx context.Context, path, albumArtist, genres string, year int) error
	UpsertTrackMetaAudio(ctx context.Context, path string, bps, depth, sr int) error
	UpsertTrackReleaseTrackMBID(ctx context.Context, path, releaseTrackMBID string) error
	UpdateTrackBatchEdit(ctx context.Context, id int64, title, artist, album, releaseMBID string) error
	UpdateTrackReplaced(ctx context.Context, id int64, newPath string, durationMS int) error
	ReassignTrackByID(ctx context.Context, id int64, disc, track int, title, recMBID string) error
	UpsertReassignedTrack(ctx context.Context, path, releaseMBID, recMBID, title string, disc, track int) error
	PutLoudnessCache(ctx context.Context, path string, sizeBytes, mtimeNs int64, gainDB, peak string) error
}

// TrackPaginator provides paginated and keyset-cursor library queries.
type TrackPaginator interface {
	ListTracksPage(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, error)
	ListTracksPageWithCursor(ctx context.Context, q TrackPageQuery) ([]LibraryTrackRow, int, string, error)
	ListAlbumsPage(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, error)
	ListAlbumsPageWithCursor(ctx context.Context, q AlbumPageQuery) ([]AlbumPageRow, int, string, error)
	ListRecentAlbums(ctx context.Context, limit int) ([]AlbumPageRow, error)
	ListArtistsPage(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, error)
	ListArtistsPageWithCursor(ctx context.Context, q ArtistPageQuery) ([]ArtistPageRow, int, string, error)
	ListGenresPage(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, error)
	ListGenresPageWithCursor(ctx context.Context, q GenrePageQuery) ([]GenrePageRow, int, string, error)
}

// TrackHealthRepo provides library health, cutoff, cover, and lyrics-upgrade queries.
type TrackHealthRepo interface {
	CountMissingMBID(ctx context.Context) (int, error)
	ListWritableTracksMissingLoudness(ctx context.Context) ([]LibraryTrackRow, error)
	ListTracksNeedingLyrics(ctx context.Context, retryAfter time.Duration, limit int) ([]LibraryTrackRow, error)
	ListTracksForLyricsUpgrade(ctx context.Context, cooldown time.Duration, limit int) ([]LibraryTrackRow, error)
	UpdateTrackHealthMeta(ctx context.Context, path string, hasCover *bool, coverCheckedAt *time.Time, probeStatus string, probeCheckedAt *time.Time) error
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
	ClearAlbumCoverPresenceByDirs(ctx context.Context, dirsWithoutCover []string) error
	UpdateTrackFileSnapshot(ctx context.Context, path string, sizeBytes, mtimeNs int64) error
	ListTracksCandidateCutoff(ctx context.Context, normQuery string, excludeStandardLossless bool) ([]LibraryTrackRow, error)
	ListTracksCandidateCutoffPage(ctx context.Context, normQuery string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error)
	ListCutoffAlbumGroupsPage(ctx context.Context, normQuery string, excludeLossless bool, limit, offset int) ([]CutoffAlbumGroupRow, int, int, error)
}

// CutoffAlbumGroupRow represents one SQL-grouped album row for the Cutoff Unmet view.
type CutoffAlbumGroupRow struct {
	AlbumKey         string
	ReleaseMBID      string
	ReleaseGroupMBID string
	ArtistName       string
	AlbumTitle       string
	FirstTrackID     int64
	TrackCount       int
	TrackIDs         []int64
}

// ArtistStorageRow holds aggregated disk-size metrics for a single artist.
type ArtistStorageRow struct {
	ArtistKey      string
	Name           string
	ArtistMBID     string
	TotalBytes     int64
	AlbumCount     int
	TrackCount     int
	DominantFormat string
	MaxBitDepth    int
	MaxSampleRate  int
	MaxBitrateKbps int
}

// AlbumStorageRow holds aggregated disk-size metrics for a single album.
type AlbumStorageRow struct {
	AlbumKey         string
	Title            string
	AlbumArtist      string
	ArtistMBID       string
	ReleaseMBID      string
	ReleaseGroupMBID string
	FirstTrackID     int64
	TotalBytes       int64
	TrackCount       int
	Format           string
	BitDepth         int
	SampleRate       int
	BitrateKbps      int
	DirPath          string
	ReadOnly         bool
}

// StorageTotals holds library-wide size and entity counts derived from size_bytes rollups.
type StorageTotals struct {
	TotalBytes  int64
	TrackCount  int
	AlbumCount  int
	ArtistCount int
}

// TrackSummaryRepo provides library aggregate statistics, smart views, and summary maintenance.
type TrackSummaryRepo interface {
	GetStatsSummary(ctx context.Context) (StatsSummaryRow, error)
	GetStorageTotals(ctx context.Context) (StorageTotals, error)
	ListTopArtistsBySize(ctx context.Context, limit int) ([]ArtistStorageRow, error)
	ListTopAlbumsBySize(ctx context.Context, limit int) ([]AlbumStorageRow, error)
	ListGenreCounts(ctx context.Context) (map[string]int, error)
	ListFormatCounts(ctx context.Context) (map[string]int, error)
	ListQualityCounts(ctx context.Context) ([]QualityCountRow, error)
	ListUpgradeableQualityCounts(ctx context.Context) ([]QualityCountRow, error)
	CountSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool) (int, error)
	ListSmartViewTracks(ctx context.Context, smartView string, excludeStandardLossless bool, limit, offset int) ([]LibraryTrackRow, error)
	GetLibraryStatsSummary(ctx context.Context) (LibraryStatsSummary, error)
	RefreshLibrarySummaries(ctx context.Context) error
	AnalyzeLibraryTables(ctx context.Context) error
}

// TrackFolderRepo provides root and folder-level track counts.
type TrackFolderRepo interface {
	ListRootCounts(ctx context.Context, roots []string) (map[string]int, error)
	ListFolderDirCounts(ctx context.Context, pathPrefix string) ([]FolderDirCount, error)
}

// TrackRepo composes all track-related repository capabilities.
type TrackRepo interface {
	TrackReader
	TrackWriter
	TrackPaginator
	TrackHealthRepo
	TrackSummaryRepo
	TrackFolderRepo
}

type pgTrackRepo struct {
	db                    dbConn
	rawDB                 *sql.DB
	inTx                  *sql.Tx
	librarySeq            *atomic.Uint64
	summarySched          *summaryScheduler
	pendingSummaryRefresh *atomic.Bool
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
		   OR LOWER(lt.artist_credit) LIKE $1 ESCAPE '\'
		   OR LOWER(lt.album_title) LIKE $1 ESCAPE '\'
		   OR LOWER(lt.track_title) LIKE $1 ESCAPE '\'
		   OR LOWER(m.album_artist) LIKE $1 ESCAPE '\'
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
		SELECT lt.path, COALESCE(m.bitrate_kbps, 0), COALESCE(m.bit_depth, 0), COALESCE(m.sample_rate, 0), COALESCE(lt.duration_ms, 0), lt.ignore_cutoff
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
		if rows.Scan(&row.Path, &row.BitrateKbps, &row.BitDepth, &row.SampleRate, &row.DurationMS, &row.IgnoreCutoff) == nil && row.Path != "" {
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
		err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM library_tracks WHERE recording_mbid = $1::uuid)`, recMBID).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("HasTrackByRecordingOrName mbid: %w", err)
		}
		if exists {
			return true, nil
		}
	}
	if artist != "" && title != "" {
		err := r.db.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM library_tracks
				WHERE LOWER(artist_credit) = LOWER($1)
				  AND LOWER(track_title) = LOWER($2)
			)`, artist, title).Scan(&exists)
		if err != nil {
			return false, fmt.Errorf("HasTrackByRecordingOrName name: %w", err)
		}
		if exists {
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
		WHERE (LOWER(m.album_artist) = $1 OR (COALESCE(m.album_artist, '') = '' AND LOWER(lt.artist_credit) = $1))
		  AND lt.album_title <> ''`, normArt)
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
