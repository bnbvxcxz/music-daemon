package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"

	"golang.org/x/text/unicode/norm"
)

// NormalizeSortQuery normalizes pagination and sort fields on a LibraryQuery.
func NormalizeSortQuery(q LibraryQuery) LibraryQuery {
	switch strings.ToLower(strings.TrimSpace(q.Tab)) {
	case "albums", "artists", "tracks", "genres", "folders", "search":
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
		switch q.Tab {
		case "artists":
			q.Sort = "alb_artist"
		case "tracks":
			q.Sort = "last_added"
		default:
			q.Sort = "last_added"
		}
	}
	if strings.EqualFold(strings.TrimSpace(q.View), "list") {
		q.View = "list"
	} else {
		q.View = "grid"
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

type libraryAggKey struct {
	artistMode string
	groupByRG  bool
}

type libraryAggResult struct {
	albums         []LibraryAlbumRow
	artists        []LibraryArtistRow
	genres         []LibraryGenreRow
	albumMap       map[string]*LibraryAlbumRow
	trackAlbumKeys []string
	albumCount     int
	artistCount    int
	genreCount     int
	readOnlyCnt    int
	writableCnt    int
}

type librarySnapshot struct {
	seq            uint64
	allTracks      []LibraryTrackRow
	artistIdentity *matcher.ArtistIdentityIndex
	releaseRGMap   map[string]string
	byNormArtist   map[string][]int

	aggMu sync.Mutex
	aggs  map[libraryAggKey]*libraryAggResult
}

func (b *StoreBackend) currentLibrarySeq() uint64 {
	if b != nil && b.st != nil {
		return b.st.LibrarySeq()
	}
	return 0
}

func (b *StoreBackend) peekLibrarySnapshot() *librarySnapshot {
	if b == nil {
		return nil
	}
	seq := b.currentLibrarySeq()
	b.libCacheMu.RLock()
	snap := b.libCache
	b.libCacheMu.RUnlock()
	if snap != nil && snap.seq == seq {
		return snap
	}
	return nil
}

func (b *StoreBackend) getOrBuildLibrarySnapshot(ctx context.Context) (*librarySnapshot, error) {
	if snap := b.peekLibrarySnapshot(); snap != nil {
		return snap, nil
	}
	seq := b.currentLibrarySeq()
	key := fmt.Sprintf("lib:%d", seq)
	v, err, _ := b.libCacheSF.Do(key, func() (any, error) {
		if snap := b.peekLibrarySnapshot(); snap != nil {
			return snap, nil
		}
		allTracks, err := b.loadAllLibraryTracks(ctx)
		if err != nil {
			return nil, err
		}
		identity, releaseRGMap := b.buildLibraryArtistIndexAndRGMap(ctx, allTracks, true)
		splitCache := make(map[string][]string, len(allTracks)/8+16)
		byNormArtist := make(map[string][]int, len(allTracks)/4+16)
		addNormKey := func(normKey string, idx int, seen map[string]bool) {
			if normKey == "" || seen[normKey] {
				return
			}
			seen[normKey] = true
			byNormArtist[normKey] = append(byNormArtist[normKey], idx)
		}
		splitCached := func(raw string) []string {
			if cached, ok := splitCache[raw]; ok {
				return cached
			}
			parts := matcher.SplitCreditedArtists(ctx, raw, nil, nil, identity)
			splitCache[raw] = parts
			return parts
		}
		for idx, tr := range allTracks {
			seen := make(map[string]bool, 4)
			for _, field := range []string{tr.AlbumArtist, tr.ArtistCredit} {
				if strings.TrimSpace(field) == "" {
					continue
				}
				addNormKey(matcher.NormalizeText(field), idx, seen)
				if canon, _, ok := identity.Resolve(field); ok {
					addNormKey(matcher.NormalizeText(canon), idx, seen)
				}
				for _, part := range splitCached(field) {
					addNormKey(matcher.NormalizeText(part), idx, seen)
					if canon, _, ok := identity.Resolve(part); ok {
						addNormKey(matcher.NormalizeText(canon), idx, seen)
					}
				}
			}
		}
		snap := &librarySnapshot{
			seq:            seq,
			allTracks:      allTracks,
			artistIdentity: identity,
			releaseRGMap:   releaseRGMap,
			byNormArtist:   byNormArtist,
			aggs:           make(map[libraryAggKey]*libraryAggResult, 4),
		}
		b.libCacheMu.Lock()
		b.libCache = snap
		b.libCacheMu.Unlock()
		return snap, nil
	})
	if err != nil {
		return nil, fmt.Errorf("build library snapshot: %w", err)
	}
	return v.(*librarySnapshot), nil
}

func (s *librarySnapshot) getOrBuildAgg(ctx context.Context, artistMode string, groupByRG bool) *libraryAggResult {
	key := libraryAggKey{artistMode: artistMode, groupByRG: groupByRG}
	s.aggMu.Lock()
	if res, ok := s.aggs[key]; ok {
		s.aggMu.Unlock()
		return res
	}
	s.aggMu.Unlock()

	agg := NewLibraryAggregator()
	trackAlbumKeys := make([]string, len(s.allTracks))
	var roCnt, rwCnt int
	for idx, tr := range s.allTracks {
		if tr.ReadOnly {
			roCnt++
		} else {
			rwCnt++
		}
		albumKey := ComputeLibraryAlbumKey(tr, groupByRG, s.releaseRGMap)
		trackAlbumKeys[idx] = albumKey
		agg.AddTrack(ctx, tr, albumKey, artistMode, s.artistIdentity)
	}
	agg.finalizeDeferredArtists(ctx, artistMode, s.artistIdentity)

	albums := make([]LibraryAlbumRow, 0, len(agg.albumMap))
	for _, alb := range agg.albumMap {
		albums = append(albums, *alb)
	}
	artists := make([]LibraryArtistRow, 0, len(agg.artistMap))
	for _, art := range agg.artistMap {
		artists = append(artists, *art)
	}
	genres := make([]LibraryGenreRow, 0, len(agg.genreMap))
	for _, g := range agg.genreMap {
		genres = append(genres, *g)
	}
	sort.Slice(genres, func(i, j int) bool {
		if genres[i].TrackCount != genres[j].TrackCount {
			return genres[i].TrackCount > genres[j].TrackCount
		}
		return cmpFold(genres[i].Name, genres[j].Name) < 0
	})
	res := &libraryAggResult{
		albums:         albums,
		artists:        artists,
		genres:         genres,
		albumMap:       agg.albumMap,
		trackAlbumKeys: trackAlbumKeys,
		albumCount:     len(agg.albumMap),
		artistCount:    len(agg.artistMap),
		genreCount:     len(agg.genreMap),
		readOnlyCnt:    roCnt,
		writableCnt:    rwCnt,
	}
	s.aggMu.Lock()
	if existing, ok := s.aggs[key]; ok {
		s.aggMu.Unlock()
		return existing
	}
	s.aggs[key] = res
	s.aggMu.Unlock()
	return res
}

func (s *librarySnapshot) lookupArtistTracks(names ...string) []LibraryTrackRow {
	if s == nil {
		return nil
	}
	seenIdx := make(map[int]bool)
	var indices []int
	addKey := func(normKey string) {
		if normKey == "" {
			return
		}
		for _, idx := range s.byNormArtist[normKey] {
			if !seenIdx[idx] {
				seenIdx[idx] = true
				indices = append(indices, idx)
			}
		}
	}
	for _, name := range names {
		addKey(matcher.NormalizeText(name))
		if s.artistIdentity != nil {
			if canon, _, ok := s.artistIdentity.Resolve(name); ok {
				addKey(matcher.NormalizeText(canon))
			}
		}
	}
	slices.Sort(indices)
	out := make([]LibraryTrackRow, 0, len(indices))
	for _, idx := range indices {
		out = append(out, s.allTracks[idx])
	}
	return out
}

// GetLibrary implements GetLibrary.
func (b *StoreBackend) GetLibrary(ctx context.Context, q LibraryQuery) (LibraryView, error) {
	q = NormalizeSortQuery(q)
	scan := b.currentScanStatus(ctx)

	if b.st != nil && b.st.HasDB() {
		switch q.Tab {
		case "tracks":
			if view, ok, err := b.getLibraryTracksPageSQL(ctx, q, scan); ok || err != nil {
				return view, err
			}
		case "overview", "albums", "artists", "genres":
			if view, ok, err := b.getLibraryAggPageSQL(ctx, q, scan); ok || err != nil {
				return view, err
			}
		default: // "folders", "search"
			allTracks, err := b.loadLibraryTracksFiltered(ctx, q.Query)
			if err != nil {
				return LibraryView{Query: q, Scan: scan}, err
			}
			artistIdentity, releaseRGMap := b.buildLibraryArtistIndexAndRGMap(ctx, allTracks, q.GroupByRG)
			return b.buildLibraryViewFromTracks(ctx, LibraryView{Query: q, Scan: scan}, q, allTracks, artistIdentity, releaseRGMap), nil
		}
	}

	view := LibraryView{Query: q, Scan: scan}
	if snap := b.peekLibrarySnapshot(); snap != nil && q.Query == "" {
		if q.Genre == "" && !q.Starred && !q.StarredCutoff {
			return b.buildLibraryViewFromSnapshot(ctx, view, q, snap), nil
		}
		return b.buildLibraryViewFromTracks(ctx, view, q, snap.allTracks, snap.artistIdentity, snap.releaseRGMap), nil
	}
	return view, nil
}

func (b *StoreBackend) buildLibraryViewFromSnapshot(ctx context.Context, view LibraryView, q LibraryQuery, snap *librarySnapshot) LibraryView {
	view.Scan.TrackCount = len(snap.allTracks)
	view.TrackCount = len(snap.allTracks)

	res := snap.getOrBuildAgg(ctx, q.ArtistMode, q.GroupByRG)
	view.AlbumCount = res.albumCount
	view.ArtistCount = res.artistCount
	view.GenreCount = res.genreCount
	view.ReadOnlyCnt = res.readOnlyCnt
	view.WritableCnt = res.writableCnt

	albums := slices.Clone(res.albums)
	SortLibraryAlbums(albums, q.Sort, q.Dir)
	artists := slices.Clone(res.artists)
	sortLibraryArtists(artists, q.Sort, q.Dir)
	genres := slices.Clone(res.genres)
	var filteredTracks []LibraryTrackRow
	if q.Tab == "tracks" {
		filteredTracks = slices.Clone(snap.allTracks)
	}
	b.paginateLibraryView(ctx, &view, q, snap.allTracks, res.trackAlbumKeys, res.albumMap, albums, artists, filteredTracks, genres)
	return view
}

func (b *StoreBackend) buildLibraryViewFromTracks(
	ctx context.Context,
	view LibraryView,
	q LibraryQuery,
	allTracks []LibraryTrackRow,
	artistIdentity *matcher.ArtistIdentityIndex,
	releaseRGMap map[string]string,
) LibraryView {
	view.Scan.TrackCount = len(allTracks)
	view.TrackCount = len(allTracks)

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
	view.GenreCount = len(agg.genreMap)
	b.paginateLibraryView(ctx, &view, q, allTracks, trackAlbumKeys, agg.albumMap, albums, artists, filteredTracks, genres)
	return view
}

func (b *StoreBackend) paginateLibraryView(
	ctx context.Context,
	view *LibraryView,
	q LibraryQuery,
	allTracks []LibraryTrackRow,
	trackAlbumKeys []string,
	albumMap map[string]*LibraryAlbumRow,
	albums []LibraryAlbumRow,
	artists []LibraryArtistRow,
	filteredTracks []LibraryTrackRow,
	genres []LibraryGenreRow,
) {
	switch q.Tab {
	case "overview":
		if len(albums) > 12 {
			albums = albums[:12]
		}
		artists = nil
		filteredTracks = nil
		genres = nil
	case "albums":
		albums, view.Pagination = PaginateSlice(albums, q.Page, q.Limit, 48)
	case "artists":
		view.MergeSuggestions = b.suggestOfflineArtistMerges(ctx, artists, allTracks)
		artists, view.Pagination = PaginateSlice(artists, q.Page, q.Limit, 48)
	case "tracks":
		SortLibraryTracks(filteredTracks, q.Sort, q.Dir)
		filteredTracks, view.Pagination = PaginateSlice(filteredTracks, q.Page, q.Limit, 50)
	case "genres":
		genres, view.Pagination = PaginateSlice(genres, q.Page, q.Limit, 50)
	case "folders":
		b.PopulateLibraryFolders(ctx, view, q, allTracks, trackAlbumKeys, albumMap)
		if len(view.Albums) > 0 {
			albums, view.Pagination = PaginateSlice(view.Albums, q.Page, q.Limit, 48)
		} else {
			albums = nil
			view.Folders, view.Pagination = PaginateSlice(view.Folders, q.Page, q.Limit, 48)
		}
	}
	view.Albums = albums
	view.Artists = artists
	view.Tracks = filteredTracks
	view.Genres = genres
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
	splitCache           map[string][]string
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
		Query:         q.Query,
		Genre:         q.Genre,
		Starred:       q.Starred,
		StarredCutoff: q.StarredCutoff,
		Sort:          q.Sort,
		Dir:           q.Dir,
		Limit:         limit,
		Offset:        offset,
	})
	if err != nil {
		return LibraryView{}, false, err
	}
	totalPages := max(1, (total+limit-1)/limit)
	if page > totalPages {
		page = totalPages
		offset = (page - 1) * limit
		dbRows, total, err = b.st.Tracks().ListTracksPage(qCtx, store.TrackPageQuery{
			Query:         q.Query,
			Genre:         q.Genre,
			Starred:       q.Starred,
			StarredCutoff: q.StarredCutoff,
			Sort:          q.Sort,
			Dir:           q.Dir,
			Limit:         limit,
			Offset:        offset,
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

func (b *StoreBackend) getLibraryAggPageSQL(ctx context.Context, q LibraryQuery, scan LibraryScanStatus) (LibraryView, bool, error) {
	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	stats, err := b.st.Tracks().GetLibraryStatsSummary(qCtx)
	if err != nil {
		return LibraryView{}, false, err
	}
	scan.TrackCount = stats.TrackCount
	view := LibraryView{
		Query:       q,
		Scan:        scan,
		AlbumCount:  stats.AlbumCount,
		ArtistCount: stats.ArtistCount,
		TrackCount:  stats.TrackCount,
		GenreCount:  stats.GenreCount,
		ReadOnlyCnt: stats.ReadOnlyCnt,
		WritableCnt: stats.WritableCnt,
	}

	identity := matcher.NewArtistIdentityIndex(nil)
	if q.Tab == "overview" || q.Tab == "albums" || q.Tab == "artists" {
		b.loadDBArtistsAndRGs(qCtx, identity, false)
	}

	switch q.Tab {
	case "overview", "albums":
		limit := 12
		page := 1
		if q.Tab == "albums" {
			limit = q.Limit
			if limit <= 0 {
				limit = 48
			}
			if limit > 200 {
				limit = 200
			}
			page = max(1, q.Page)
		}
		offset := (page - 1) * limit
		aq := store.AlbumPageQuery{
			Query:         q.Query,
			Genre:         q.Genre,
			Starred:       q.Starred,
			StarredCutoff: q.StarredCutoff,
			GroupByRG:     q.GroupByRG,
			Sort:          q.Sort,
			Dir:           q.Dir,
			Limit:         limit,
			Offset:        offset,
		}
		rows, total, err := b.st.Tracks().ListAlbumsPage(qCtx, aq)
		if err != nil {
			return LibraryView{}, false, err
		}
		totalPages := max(1, (total+limit-1)/limit)
		if q.Tab == "albums" && page > totalPages {
			page = totalPages
			aq.Offset = (page - 1) * limit
			rows, total, err = b.st.Tracks().ListAlbumsPage(qCtx, aq)
			if err != nil {
				return LibraryView{}, false, err
			}
		}
		albums := make([]LibraryAlbumRow, 0, len(rows))
		for _, r := range rows {
			cover := fmt.Sprintf("/covers/track/%d", r.FirstTrackID)
			if r.ReleaseMBID != "" {
				cover = "/covers/" + r.ReleaseMBID
			} else if domain.IsValidMBID(r.ReleaseGroupMBID) {
				cover = "/covers/" + r.ReleaseGroupMBID
			}
			var remoteDetailURL string
			if domain.IsValidMBID(r.ReleaseGroupMBID) || domain.IsValidMBID(r.ReleaseMBID) {
				remoteDetailURL = canonicalAlbumURL(r.ReleaseGroupMBID, r.ReleaseMBID, 0)
			}
			var artistMBID string
			if _, mbid, found := identity.Resolve(r.AlbumArtist); found {
				artistMBID = mbid
			}
			tier := judge.ClassifyAdvertisedQuality(r.FirstTrackPath, r.BitrateKbps, r.BitDepth, r.SampleRate)
			albums = append(albums, LibraryAlbumRow{
				ReleaseMBID:      r.ReleaseMBID,
				ReleaseGroupMBID: r.ReleaseGroupMBID,
				FirstTrackID:     r.FirstTrackID,
				DetailURL:        localAlbumURL(r.FirstTrackID),
				RemoteDetailURL:  remoteDetailURL,
				AlbumArtist:      norm.NFC.String(r.AlbumArtist),
				ArtistMBID:       artistMBID,
				Title:            norm.NFC.String(r.Title),
				Year:             r.Year,
				TrackCount:       r.TrackCount,
				DiscCount:        r.DiscCount,
				CoverURL:         cover,
				Quality:          string(tier),
				ReadOnly:         r.ReadOnly,
				LastAdded:        FormatTimeInCtx(ctx, r.CreatedAt, "2006-01-02 15:04"),
				CTime:            FormatTimeInCtx(ctx, r.Ctime, "2006-01-02 15:04"),
			})
		}
		view.Albums = albums
		if q.Tab == "albums" {
			view.Pagination = buildPageMeta(page, limit, total, totalPages)
		}
	case "artists":
		limit := q.Limit
		if limit <= 0 {
			limit = 48
		}
		if limit > 200 {
			limit = 200
		}
		page := max(1, q.Page)
		aq := store.ArtistPageQuery{
			Query:         q.Query,
			Genre:         q.Genre,
			Starred:       q.Starred,
			StarredCutoff: q.StarredCutoff,
			ArtistMode:    q.ArtistMode,
			Sort:          q.Sort,
			Dir:           q.Dir,
			Limit:         limit,
			Offset:        (page - 1) * limit,
		}
		rows, total, err := b.st.Tracks().ListArtistsPage(qCtx, aq)
		if err != nil {
			return LibraryView{}, false, err
		}
		totalPages := max(1, (total+limit-1)/limit)
		if page > totalPages {
			page = totalPages
			aq.Offset = (page - 1) * limit
			rows, total, err = b.st.Tracks().ListArtistsPage(qCtx, aq)
			if err != nil {
				return LibraryView{}, false, err
			}
		}
		artists := make([]LibraryArtistRow, 0, len(rows))
		for _, r := range rows {
			name := norm.NFC.String(r.Name)
			var mbid string
			if _, resolved, found := identity.Resolve(name); found {
				mbid = resolved
			}
			artists = append(artists, LibraryArtistRow{
				Name:       name,
				MBID:       mbid,
				AlbumCount: r.AlbumCount,
				TrackCount: r.TrackCount,
				LastAdded:  FormatTimeInCtx(ctx, r.CreatedAt, "2006-01-02 15:04"),
				CTime:      FormatTimeInCtx(ctx, r.Ctime, "2006-01-02 15:04"),
			})
		}
		view.Artists = artists
		view.MergeSuggestions = b.suggestOfflineArtistMerges(ctx, artists, nil)
		view.Pagination = buildPageMeta(page, limit, total, totalPages)
	case "genres":
		limit := q.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		page := max(1, q.Page)
		gq := store.GenrePageQuery{
			Query:         q.Query,
			Starred:       q.Starred,
			StarredCutoff: q.StarredCutoff,
			Limit:         limit,
			Offset:        (page - 1) * limit,
		}
		rows, total, err := b.st.Tracks().ListGenresPage(qCtx, gq)
		if err != nil {
			return LibraryView{}, false, err
		}
		totalPages := max(1, (total+limit-1)/limit)
		if page > totalPages {
			page = totalPages
			gq.Offset = (page - 1) * limit
			rows, total, err = b.st.Tracks().ListGenresPage(qCtx, gq)
			if err != nil {
				return LibraryView{}, false, err
			}
		}
		genres := make([]LibraryGenreRow, 0, len(rows))
		for _, r := range rows {
			genres = append(genres, LibraryGenreRow{
				Name:       r.Name,
				AlbumCount: r.AlbumCount,
				TrackCount: r.TrackCount,
			})
		}
		view.Genres = genres
		view.Pagination = buildPageMeta(page, limit, total, totalPages)
	}
	return view, true, nil
}

func buildPageMeta(page, limit, total, totalPages int) PageMeta {
	return PageMeta{
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
		HasPrev:    page > 1,
		HasNext:    page < totalPages,
		PrevPage:   max(1, page-1),
		NextPage:   min(totalPages, page+1),
	}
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

func (b *StoreBackend) loadAliasToMBIDMap(ctx context.Context) map[string]string {
	aliasToMBID := make(map[string]string)
	if b.st != nil && b.st.HasDB() {
		if dbArtists, err := b.st.Artists().ListArtists(ctx, ""); err == nil {
			for _, a := range dbArtists {
				mbid := domain.NormalizeMBID(a.MBID)
				if mbid == "" {
					continue
				}
				if k := matcher.CrossScriptArtistKey(a.Name); k != "" {
					aliasToMBID[k] = mbid
				}
			}
		}
	}
	b.mu.RLock()
	for mbid, view := range b.artistState {
		normMBID := domain.NormalizeMBID(mbid)
		if normMBID == "" {
			continue
		}
		if k := matcher.CrossScriptArtistKey(view.Profile.Name); k != "" {
			aliasToMBID[k] = normMBID
		}
		for _, al := range view.Profile.Aliases {
			if k := matcher.CrossScriptArtistKey(al); k != "" {
				aliasToMBID[k] = normMBID
			}
		}
		for _, ae := range view.Profile.AliasEntries {
			if k := matcher.CrossScriptArtistKey(ae.Name); k != "" {
				aliasToMBID[k] = normMBID
			}
		}
	}
	b.mu.RUnlock()
	return aliasToMBID
}

func (b *StoreBackend) suggestOfflineArtistMerges(ctx context.Context, artists []LibraryArtistRow, allTracks []LibraryTrackRow) []ArtistMergeSuggestion {
	if len(artists) < 2 {
		return nil
	}
	byScriptKey := make(map[string][]LibraryArtistRow)
	byAliasKey := make(map[string][]LibraryArtistRow)
	aliasToMBID := b.loadAliasToMBIDMap(ctx)
	for _, a := range artists {
		k := matcher.CrossScriptArtistKey(a.Name)
		if k == "" {
			continue
		}
		byScriptKey[k] = append(byScriptKey[k], a)
		if mbid := aliasToMBID[k]; mbid != "" {
			byAliasKey[mbid] = append(byAliasKey[mbid], a)
		}
	}

	var out []ArtistMergeSuggestion
	seenGroup := make(map[string]bool)
	addGroup := func(group []LibraryArtistRow, reason string) {
		if len(group) < 2 {
			return
		}
		sort.SliceStable(group, func(i, j int) bool {
			if (group[i].MBID != "") != (group[j].MBID != "") {
				return group[i].MBID != ""
			}
			return group[i].TrackCount > group[j].TrackCount
		})
		names := make([]string, 0, len(group))
		var targetMBID string
		distinctMBIDs := make(map[string]bool)
		for _, g := range group {
			names = append(names, g.Name)
			if m := domain.NormalizeMBID(g.MBID); m != "" {
				distinctMBIDs[m] = true
				if targetMBID == "" {
					targetMBID = m
				}
			}
		}
		if len(distinctMBIDs) > 1 {
			return
		}
		key := strings.Join(names, "\x00")
		if seenGroup[key] {
			return
		}
		seenGroup[key] = true
		out = append(out, ArtistMergeSuggestion{
			SourceArtists: names,
			TargetName:    group[0].Name,
			TargetMBID:    targetMBID,
			Reason:        reason,
		})
	}

	for _, grp := range byAliasKey {
		addGroup(grp, "Cached MusicBrainz alias match")
	}
	for _, grp := range byScriptKey {
		addGroup(grp, "Cross-script / Kana-Romaji match")
	}
	appendSharedReleaseSuggestions(artists, allTracks, addGroup, len(out))
	if len(out) > 25 {
		out = out[:25]
	}
	return out
}

func appendSharedReleaseSuggestions(artists []LibraryArtistRow, allTracks []LibraryTrackRow, addGroup func([]LibraryArtistRow, string), current int) {
	if len(allTracks) == 0 || current >= 25 {
		return
	}
	artistByName := make(map[string]LibraryArtistRow, len(artists))
	for _, a := range artists {
		artistByName[a.Name] = a
	}
	byRel := make(map[string]map[string]bool)
	for _, tr := range allTracks {
		art := strings.TrimSpace(domain.FirstNonEmpty(tr.AlbumArtist, tr.ArtistCredit))
		if art == "" {
			continue
		}
		relKey := domain.FirstNonEmpty(domain.NormalizeMBID(tr.ReleaseMBID), filepath.Dir(tr.Path))
		if relKey == "" || relKey == "." {
			continue
		}
		if byRel[relKey] == nil {
			byRel[relKey] = make(map[string]bool)
		}
		byRel[relKey][art] = true
	}
	for _, set := range byRel {
		if len(set) < 2 || len(set) > 4 {
			continue
		}
		var grp []LibraryArtistRow
		for name := range set {
			if row, ok := artistByName[name]; ok {
				grp = append(grp, row)
			}
		}
		addGroup(grp, "Shared release / album directory")
	}
}

// GetActivity implements GetActivity.
