package app

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/store"

	"golang.org/x/text/unicode/norm"
)

// NormalizeSortQuery normalizes pagination and sort fields on a LibraryQuery.
func NormalizeSortQuery(q LibraryQuery) LibraryQuery {
	switch strings.ToLower(strings.TrimSpace(q.Tab)) {
	case "albums", "artists", "tracks", "genres", "folders":
		q.Tab = strings.ToLower(strings.TrimSpace(q.Tab))
	case "alb_artists":
		q.Tab = "artists"
	default:
		q.Tab = "overview"
	}
	if fp := strings.TrimSpace(q.FolderPath); fp != "" {
		fp = filepath.Clean(fp)
		if fp == "." {
			fp = ""
		}
		q.FolderPath = fp
	}
	if strings.EqualFold(strings.TrimSpace(q.ArtistMode), "track_artists") {
		q.ArtistMode = "track_artists"
	} else {
		q.ArtistMode = "album_artists"
	}
	switch strings.ToLower(strings.TrimSpace(q.Sort)) {
	case "ctime", "last_added", "alb_artist", "artist", "album", "title", "year", "quality":
		q.Sort = strings.ToLower(strings.TrimSpace(q.Sort))
		if q.Sort == "artist" {
			q.Sort = "alb_artist"
		}
	default:
		q.Sort = "last_added"
	}
	switch {
	case strings.EqualFold(strings.TrimSpace(q.Dir), "asc"):
		q.Dir = "asc"
	case strings.EqualFold(strings.TrimSpace(q.Dir), "desc"):
		q.Dir = "desc"
	case q.Sort == "ctime" || q.Sort == "last_added" || q.Sort == "year" || q.Sort == "quality":
		q.Dir = "desc"
	default:
		q.Dir = "asc"
	}
	q.Genre = strings.TrimSpace(q.Genre)
	q.Query = strings.TrimSpace(q.Query)
	return q
}

func (b *StoreBackend) loadAllLibraryTracks(ctx context.Context) ([]LibraryTrackRow, error) {
	return b.loadLibraryTracksFiltered(ctx, "")
}

func (b *StoreBackend) loadLibraryTracksFiltered(ctx context.Context, normQuery string) ([]LibraryTrackRow, error) {
	if !b.st.HasDB() {
		return nil, nil
	}
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	var dbRows []store.LibraryTrackRow
	var err error
	if strings.TrimSpace(normQuery) != "" {
		dbRows, err = b.st.Tracks().SearchTracks(qCtx, normQuery)
	} else {
		dbRows, err = b.st.Tracks().ListTracks(qCtx)
	}
	if err != nil {
		return nil, err
	}
	return mapStoreTracksToWeb(ctx, dbRows, prof), nil
}

func mapStoreTracksToWeb(ctx context.Context, dbRows []store.LibraryTrackRow, prof judge.QualityProfile) []LibraryTrackRow {
	out := make([]LibraryTrackRow, 0, len(dbRows))
	for _, tr := range dbRows {
		r := LibraryTrackRow{
			TrackRow: TrackRow{
				ID:               tr.ID,
				Path:             tr.Path,
				ReadOnly:         tr.ReadOnly,
				DiscNumber:       tr.DiscNumber,
				TrackNumber:      tr.TrackNumber,
				Title:            tr.TrackTitle,
				ArtistCredit:     tr.ArtistCredit,
				DurationMS:       tr.DurationMS,
				ReleaseMBID:      tr.ReleaseMBID,
				RecordingMBID:    tr.RecordingMBID,
				LyricStatus:      tr.LyricStatus,
				IgnoreCutoff:     tr.IgnoreCutoff,
				IgnoreMBMatching: tr.IgnoreMBMatching,
				Starred:          tr.Starred,
				ReleaseTrackMBID: tr.ReleaseTrackMBID,
			},
			ReleaseGroupMBID:    tr.ReleaseGroupMBID,
			Genres:              tr.Genres,
			AlbumArtist:         tr.AlbumArtist,
			AlbumTitle:          tr.AlbumTitle,
			Year:                tr.Year,
			untaggedAlbumArtist: strings.TrimSpace(tr.AlbumArtist) == "",
		}
		if r.Title == "" {
			r.Title = strings.TrimSuffix(filepath.Base(r.Path), filepath.Ext(r.Path))
		}
		if r.ArtistCredit == "" {
			r.ArtistCredit = "Unknown Artist"
		}
		if r.AlbumArtist == "" {
			r.AlbumArtist = r.ArtistCredit
		}
		if r.AlbumTitle == "" {
			r.AlbumTitle = "Unknown Album"
		}
		r.Title = norm.NFC.String(r.Title)
		r.ArtistCredit = norm.NFC.String(r.ArtistCredit)
		r.AlbumArtist = norm.NFC.String(r.AlbumArtist)
		r.AlbumTitle = norm.NFC.String(r.AlbumTitle)
		r.Owned = true

		tier := judge.ClassifyAdvertisedQuality(r.Path, tr.BitrateKbps, tr.BitDepth, tr.SampleRate)
		r.QualityLabel = string(tier)
		if !r.IgnoreCutoff && (tr.BitrateKbps > 0 || tr.SampleRate > 0 || !isLosslessExt(r.Path)) {
			r.NeedsUpgrade = !MeetsQualityCutoff(tier, prof)
		}
		r.LastAdded = FormatTimeInCtx(ctx, tr.CreatedAt, "2006-01-02 15:04")
		r.CTime = FormatTimeInCtx(ctx, tr.Ctime, "2006-01-02 15:04")
		out = append(out, r)
	}
	return out
}

func isLosslessExt(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".flac", ".wav", ".alac", ".aiff":
		return true
	default:
		return false
	}
}

func cmpFold(a, b string) int {
	la := strings.ToLower(norm.NFC.String(a))
	lb := strings.ToLower(norm.NFC.String(b))
	if la < lb {
		return -1
	}
	if la > lb {
		return 1
	}
	return 0
}

func applySortDir(cmp int, dir string) bool {
	if dir == "desc" {
		return cmp > 0
	}
	return cmp < 0
}

// GetLibrary implements GetLibrary.
func (b *StoreBackend) GetLibrary(ctx context.Context, q LibraryQuery) (LibraryView, error) {
	q = NormalizeSortQuery(q)
	scan := b.currentScanStatus(ctx)

	if q.Tab == "tracks" && !q.Starred && !q.StarredCutoff && b.st != nil && b.st.HasDB() {
		if view, ok, err := b.getLibraryTracksPageSQL(ctx, q, scan); ok || err != nil {
			return view, err
		}
	}

	allTracks, err := b.loadLibraryTracksFiltered(ctx, q.Query)
	if err != nil {
		return LibraryView{Query: q, Scan: scan}, err
	}
	scan.TrackCount = len(allTracks)

	artistIdentity, releaseRGMap := b.buildLibraryArtistIndexAndRGMap(ctx, allTracks, q.GroupByRG)
	view := LibraryView{Query: q, Scan: scan}
	agg := NewLibraryAggregator()
	trackAlbumKeys := make([]string, len(allTracks))
	var filteredTracks []LibraryTrackRow

	for idx, tr := range allTracks {
		if tr.ReadOnly {
			view.ReadOnlyCnt++
		} else {
			view.WritableCnt++
		}
		albumKey := ComputeLibraryAlbumKey(tr, q.GroupByRG, releaseRGMap)
		trackAlbumKeys[idx] = albumKey
		agg.AddTrack(ctx, tr, albumKey, q.ArtistMode, artistIdentity)
		if trackMatchesLibraryFilter(tr, q) {
			filteredTracks = append(filteredTracks, tr)
		}
	}
	agg.finalizeDeferredArtists(ctx, q.ArtistMode, artistIdentity)

	albums, artists, genres := agg.BuildSorted(q)
	view.AlbumCount = len(agg.albumMap)
	view.ArtistCount = len(agg.artistMap)
	view.TrackCount = len(allTracks)
	view.GenreCount = len(agg.genreMap)

	switch q.Tab {
	case "albums":
		albums, view.Pagination = PaginateSlice(albums, q.Page, q.Limit, 48)
	case "artists":
		artists, view.Pagination = PaginateSlice(artists, q.Page, q.Limit, 48)
	case "tracks":
		SortLibraryTracks(filteredTracks, q.Sort, q.Dir)
		filteredTracks, view.Pagination = PaginateSlice(filteredTracks, q.Page, q.Limit, 50)
	case "genres":
		genres, view.Pagination = PaginateSlice(genres, q.Page, q.Limit, 50)
	case "folders":
		b.PopulateLibraryFolders(ctx, &view, q, allTracks, trackAlbumKeys, agg.albumMap)
		albums = view.Albums
	}
	view.Albums = albums
	view.Artists = artists
	view.Tracks = filteredTracks
	view.Genres = genres
	return view, nil
}

func (b *StoreBackend) currentScanStatus(ctx context.Context) LibraryScanStatus {
	b.scanMu.RLock()
	defer b.scanMu.RUnlock()
	scan := LibraryScanStatus{
		Scanning:  b.scanRunning,
		LastError: b.lastScanErr,
	}
	if !b.lastScanAt.IsZero() {
		scan.LastScanAt = FormatTimeInCtx(ctx, b.lastScanAt, "2006-01-02 15:04:05 MST")
	}
	return scan
}

func matchesQueryFold(query string, fields ...string) bool {
	if query == "" {
		return true
	}
	ql := strings.ToLower(query)
	qf := domain.FoldSearchText(query)
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), ql) {
			return true
		}
		if qf != "" && strings.Contains(domain.FoldSearchText(f), qf) {
			return true
		}
	}
	return false
}

func trackMatchesLibraryFilter(tr LibraryTrackRow, q LibraryQuery) bool {
	if q.Starred && !tr.Starred {
		return false
	}
	if q.StarredCutoff && (!tr.Starred || !tr.NeedsUpgrade) {
		return false
	}
	if q.Genre != "" && !strings.Contains(strings.ToLower(tr.Genres), strings.ToLower(q.Genre)) {
		return false
	}
	return matchesQueryFold(q.Query, tr.Title, tr.ArtistCredit, tr.AlbumArtist, tr.AlbumTitle)
}

type deferredArtistTrack struct {
	tr       LibraryTrackRow
	albumKey string
}

// LibraryAggregator aggregates library tracks into album and artist rows.
type LibraryAggregator struct {
	albumMap             map[string]*LibraryAlbumRow
	albumDiscs           map[string]map[int]bool
	albumArtistCounts    map[string]map[string]int
	albumArtistDisplay   map[string]map[string]string
	albumExplicitAACount map[string]int
	artistMap            map[string]*LibraryArtistRow
	artistAlbums         map[string]map[string]bool
	deferredArtists      []deferredArtistTrack
	genreMap             map[string]*LibraryGenreRow
	genreAlbums          map[string]map[string]bool
}

func (b *StoreBackend) getLibraryTracksPageSQL(ctx context.Context, q LibraryQuery, scan LibraryScanStatus) (LibraryView, bool, error) {
	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	stats, err := b.st.Tracks().GetLibraryStatsSummary(qCtx)
	if err != nil {
		return LibraryView{}, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	page := max(1, q.Page)
	offset := (page - 1) * limit
	dbRows, total, err := b.st.Tracks().ListTracksPage(qCtx, store.TrackPageQuery{
		Query:  q.Query,
		Genre:  q.Genre,
		Sort:   q.Sort,
		Dir:    q.Dir,
		Limit:  limit,
		Offset: offset,
	})
	if err != nil {
		return LibraryView{}, false, err
	}
	totalPages := max(1, (total+limit-1)/limit)
	if page > totalPages {
		page = totalPages
		offset = (page - 1) * limit
		dbRows, total, err = b.st.Tracks().ListTracksPage(qCtx, store.TrackPageQuery{
			Query:  q.Query,
			Genre:  q.Genre,
			Sort:   q.Sort,
			Dir:    q.Dir,
			Limit:  limit,
			Offset: offset,
		})
		if err != nil {
			return LibraryView{}, false, err
		}
	}
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	scan.TrackCount = stats.TrackCount
	return LibraryView{
		Query:       q,
		Scan:        scan,
		AlbumCount:  stats.AlbumCount,
		ArtistCount: stats.ArtistCount,
		TrackCount:  stats.TrackCount,
		GenreCount:  stats.GenreCount,
		ReadOnlyCnt: stats.ReadOnlyCnt,
		WritableCnt: stats.WritableCnt,
		Tracks:      mapStoreTracksToWeb(ctx, dbRows, prof),
		Pagination: PageMeta{
			Page:       page,
			Limit:      limit,
			Total:      total,
			TotalPages: totalPages,
			HasPrev:    page > 1,
			HasNext:    page < totalPages,
			PrevPage:   max(1, page-1),
			NextPage:   min(totalPages, page+1),
		},
	}, true, nil
}

// PaginateSlice slices items for the requested page and returns pagination metadata.
func PaginateSlice[T any](items []T, page, limit, defaultLimit int) ([]T, PageMeta) {
	if defaultLimit <= 0 {
		defaultLimit = 48
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > 200 {
		limit = 200
	}
	total := len(items)
	totalPages := (total + limit - 1) / limit
	if totalPages < 1 {
		totalPages = 1
	}
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * limit
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	meta := PageMeta{
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
		HasPrev:    page > 1,
		HasNext:    page < totalPages,
		PrevPage:   max(1, page-1),
		NextPage:   min(totalPages, page+1),
	}
	return items[start:end], meta
}

// SortLibraryAlbums sorts library album rows according to sortKey and dir.
func SortLibraryAlbums(albums []LibraryAlbumRow, sortKey, dir string) {
	sort.Slice(albums, func(i, j int) bool {
		var cmp int
		switch sortKey {
		case "ctime":
			cmp = strings.Compare(albums[i].CTime, albums[j].CTime)
		case "last_added":
			cmp = strings.Compare(albums[i].LastAdded, albums[j].LastAdded)
		case "alb_artist":
			cmp = cmpFold(albums[i].AlbumArtist, albums[j].AlbumArtist)
		case "year":
			cmp = albums[i].Year - albums[j].Year
		default: // album / title
			cmp = cmpFold(albums[i].Title, albums[j].Title)
		}
		if cmp != 0 {
			return applySortDir(cmp, dir)
		}
		if c := cmpFold(albums[i].Title, albums[j].Title); c != 0 {
			return c < 0
		}
		return cmpFold(albums[i].AlbumArtist, albums[j].AlbumArtist) < 0
	})
}

// SortLibraryTracks sorts library track rows according to sortKey and dir.
func SortLibraryTracks(tracks []LibraryTrackRow, sortKey, dir string) {
	sort.Slice(tracks, func(i, j int) bool {
		a, b := tracks[i], tracks[j]
		var cmp int
		switch sortKey {
		case "ctime":
			cmp = strings.Compare(a.CTime, b.CTime)
		case "last_added":
			cmp = strings.Compare(a.LastAdded, b.LastAdded)
		case "alb_artist":
			cmp = cmpFold(domain.FirstNonEmpty(a.ArtistCredit, a.AlbumArtist), domain.FirstNonEmpty(b.ArtistCredit, b.AlbumArtist))
		case "album":
			cmp = cmpFold(a.AlbumTitle, b.AlbumTitle)
			if cmp == 0 {
				if a.DiscNumber != b.DiscNumber {
					cmp = a.DiscNumber - b.DiscNumber
				} else if a.TrackNumber != b.TrackNumber {
					cmp = a.TrackNumber - b.TrackNumber
				}
			}
		case "year":
			cmp = a.Year - b.Year
		case "quality":
			ra, rb := trackQualitySortRank(a.QualityLabel), trackQualitySortRank(b.QualityLabel)
			if ra != rb {
				cmp = ra - rb
			} else {
				cmp = cmpFold(a.QualityLabel, b.QualityLabel)
			}
		default: // title
			cmp = cmpFold(a.Title, b.Title)
		}
		if cmp != 0 {
			return applySortDir(cmp, dir)
		}
		if c := cmpFold(a.Title, b.Title); c != 0 {
			return c < 0
		}
		if c := cmpFold(a.ArtistCredit, b.ArtistCredit); c != 0 {
			return c < 0
		}
		return a.ID < b.ID
	})
}

func trackQualitySortRank(label string) int {
	t := judge.QualityTier(label)
	if t == judge.TierUnknown {
		return -1
	}
	r := judge.RankTier(t, judge.DefaultQualityProfile())
	if r >= 1000 {
		return 0
	}
	return 1000 - r
}

func sortLibraryArtists(artists []LibraryArtistRow, sortKey, dir string) {
	sort.Slice(artists, func(i, j int) bool {
		var cmp int
		switch sortKey {
		case "ctime":
			cmp = strings.Compare(artists[i].CTime, artists[j].CTime)
		case "last_added":
			cmp = strings.Compare(artists[i].LastAdded, artists[j].LastAdded)
		default:
			cmp = cmpFold(artists[i].Name, artists[j].Name)
		}
		if cmp != 0 {
			return applySortDir(cmp, dir)
		}
		return cmpFold(artists[i].Name, artists[j].Name) < 0
	})
}

// GetActivity implements GetActivity.
