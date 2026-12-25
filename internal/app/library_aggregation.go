package app

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func (b *StoreBackend) loadDBArtistsAndRGs(ctx context.Context, idx *matcher.ArtistIdentityIndex, groupByRG bool) map[string]string {
	releaseRGMap := make(map[string]string)
	if groupByRG {
		if m, rerr := b.st.Artists().ListReleaseToRGMap(ctx); rerr == nil {
			releaseRGMap = m
		}
	}
	artists, aerr := b.st.Artists().ListArtists(ctx, "")
	if aerr != nil {
		return releaseRGMap
	}
	b.registerArtistsIntoIdentity(ctx, idx, artists)
	return releaseRGMap
}

func (b *StoreBackend) loadArtistIdentityForNames(ctx context.Context, idx *matcher.ArtistIdentityIndex, names []string) {
	if !b.st.HasDB() || len(names) == 0 {
		return
	}
	artists, err := b.st.Artists().ListArtistsByNames(ctx, names)
	if err != nil {
		return
	}
	b.registerArtistsIntoIdentity(ctx, idx, artists)
}

func (b *StoreBackend) registerArtistsIntoIdentity(ctx context.Context, idx *matcher.ArtistIdentityIndex, artists []store.ArtistRow) {
	for _, a := range artists {
		var aliases []string
		b.mu.RLock()
		if cached, ok := b.artistCache.Get(a.MBID); ok {
			aliases = cached.Profile.Aliases
		} else if st, ok := b.artistState[a.MBID]; ok {
			aliases = st.Profile.Aliases
		}
		b.mu.RUnlock()
		if len(aliases) == 0 && len(artists) <= 20 {
			var cached ArtistDetailView
			if ok, _ := b.getStateJSON(ctx, "mb_artist_cache:"+a.MBID, &cached); ok {
				aliases = cached.Profile.Aliases
			}
		}
		idx.Register(a.Name, a.MBID, aliases...)
	}
}

// ComputeLibraryAlbumKey computes the grouping key for a track in library album views.
func ComputeLibraryAlbumKey(tr LibraryTrackRow, groupByRG bool, releaseRGMap map[string]string) string {
	if tr.ReleaseMBID == "" {
		return "dir:" + tagger.AlbumGroupDir(tr.Path) + "|" + strings.ToLower(strings.TrimSpace(tr.AlbumTitle))
	}
	if groupByRG {
		if rg := releaseRGMap[domain.NormalizeMBID(tr.ReleaseMBID)]; rg != "" && rg != domain.NormalizeMBID(tr.ReleaseMBID) {
			return "rg:" + rg
		}
	}
	return "rel:" + tr.ReleaseMBID
}

// NewLibraryAggregator constructs a new LibraryAggregator.
func NewLibraryAggregator() *LibraryAggregator {
	return &LibraryAggregator{
		albumMap:             make(map[string]*LibraryAlbumRow),
		albumDiscs:           make(map[string]map[int]bool),
		albumArtistCounts:    make(map[string]map[string]int),
		albumArtistDisplay:   make(map[string]map[string]string),
		albumExplicitAACount: make(map[string]int),
		artistMap:            make(map[string]*LibraryArtistRow),
		artistAlbums:         make(map[string]map[string]bool),
		splitCache:           make(map[string][]string),
		genreMap:             make(map[string]*LibraryGenreRow),
		genreAlbums:          make(map[string]map[string]bool),
	}
}

// AddTrack folds a single track row into album, artist, and genre aggregations.
func (a *LibraryAggregator) AddTrack(ctx context.Context, tr LibraryTrackRow, albumKey, artistMode string, identityIdx *matcher.ArtistIdentityIndex) {
	a.addAlbumTrack(tr, albumKey, identityIdx)
	if tr.untaggedAlbumArtist && artistMode != "track_artists" {
		a.deferredArtists = append(a.deferredArtists, deferredArtistTrack{tr: tr, albumKey: albumKey})
	} else {
		a.addArtistTrack(ctx, tr, albumKey, artistMode, identityIdx)
	}
	a.addGenreTrack(tr, albumKey)
}

func (a *LibraryAggregator) finalizeDeferredArtists(ctx context.Context, artistMode string, identityIdx *matcher.ArtistIdentityIndex) {
	for _, item := range a.deferredArtists {
		tr := item.tr
		if alb := a.albumMap[item.albumKey]; alb != nil && alb.AlbumArtist != "" {
			tr.AlbumArtist = alb.AlbumArtist
		}
		a.addArtistTrack(ctx, tr, item.albumKey, artistMode, identityIdx)
	}
}

func localAlbumURL(fallbackTrackID int64) string {
	if fallbackTrackID > 0 {
		return fmt.Sprintf("/albums/local/%d", fallbackTrackID)
	}
	return "/library?tab=albums"
}

// CanonicalArtistURL returns the canonical route for an artist (MBZ profile when MBID is valid, else local).
func CanonicalArtistURL(artistMBID, artistName string) string {
	norm := domain.NormalizeMBID(artistMBID)
	if domain.IsValidMBID(norm) {
		return "/artists/mbz/" + norm
	}
	if name := strings.TrimSpace(artistName); name != "" {
		return "/artists/local?name=" + url.QueryEscape(name)
	}
	return "/artists"
}

// CanonicalAlbumURL returns the canonical route for an album/release-group/release with local fallback.
func CanonicalAlbumURL(rgMBID, relMBID string, fallbackTrackID int64) string {
	return canonicalAlbumURL(rgMBID, relMBID, fallbackTrackID)
}

func canonicalAlbumURL(rgMBID, relMBID string, fallbackTrackID int64) string {
	rg := domain.NormalizeMBID(rgMBID)
	rel := domain.NormalizeMBID(relMBID)
	switch {
	case domain.IsValidMBID(rg) && domain.IsValidMBID(rel):
		return "/release-groups/mbz/" + rg + "?release=" + rel
	case domain.IsValidMBID(rg):
		return "/release-groups/mbz/" + rg
	case domain.IsValidMBID(rel):
		return "/releases/mbz/" + rel
	case fallbackTrackID > 0:
		return fmt.Sprintf("/albums/local/%d", fallbackTrackID)
	default:
		return "/library?tab=albums"
	}
}

func newLibraryAlbumRow(tr LibraryTrackRow, identityIdx *matcher.ArtistIdentityIndex) *LibraryAlbumRow {
	cover := fmt.Sprintf("/covers/track/%d", tr.ID)
	if tr.ReleaseMBID != "" {
		cover = "/covers/" + tr.ReleaseMBID
	} else if domain.IsValidMBID(tr.ReleaseGroupMBID) {
		cover = "/covers/" + tr.ReleaseGroupMBID
	}
	remoteDetailURL := ""
	if domain.IsValidMBID(tr.ReleaseGroupMBID) || domain.IsValidMBID(tr.ReleaseMBID) {
		remoteDetailURL = canonicalAlbumURL(tr.ReleaseGroupMBID, tr.ReleaseMBID, 0)
	}
	var artistMBID string
	if identityIdx != nil && tr.AlbumArtist != "" {
		if _, mbid, found := identityIdx.Resolve(tr.AlbumArtist); found {
			artistMBID = mbid
		}
	}
	return &LibraryAlbumRow{
		ReleaseMBID:      tr.ReleaseMBID,
		ReleaseGroupMBID: tr.ReleaseGroupMBID,
		FirstTrackID:     tr.ID,
		DetailURL:        localAlbumURL(tr.ID),
		RemoteDetailURL:  remoteDetailURL,
		AlbumArtist:      tr.AlbumArtist,
		ArtistMBID:       artistMBID,
		Title:            tr.AlbumTitle,
		Year:             tr.Year,
		CoverURL:         cover,
		Quality:          tr.QualityLabel,
		ReadOnly:         tr.ReadOnly,
		LastAdded:        tr.LastAdded,
		CTime:            tr.CTime,
	}
}

func (a *LibraryAggregator) addAlbumTrack(tr LibraryTrackRow, albumKey string, identityIdx *matcher.ArtistIdentityIndex) {
	alb, ok := a.albumMap[albumKey]
	if !ok {
		alb = newLibraryAlbumRow(tr, identityIdx)
		a.albumMap[albumKey] = alb
		a.albumDiscs[albumKey] = make(map[int]bool)
		a.albumArtistCounts[albumKey] = make(map[string]int)
		a.albumArtistDisplay[albumKey] = make(map[string]string)
	}
	alb.TrackCount++
	a.albumDiscs[albumKey][max(1, tr.DiscNumber)] = true
	alb.DiscCount = len(a.albumDiscs[albumKey])
	if tr.Year > 0 && (alb.Year == 0 || tr.Year < alb.Year) {
		alb.Year = tr.Year
	}
	if tr.LastAdded > alb.LastAdded {
		alb.LastAdded = tr.LastAdded
	}
	if tr.CTime > alb.CTime {
		alb.CTime = tr.CTime
	}
	aaKey := strings.ToLower(strings.TrimSpace(tr.AlbumArtist))
	if aaKey == "" {
		return
	}
	if !tr.untaggedAlbumArtist {
		a.albumExplicitAACount[albumKey]++
	}
	a.albumArtistCounts[albumKey][aaKey]++
	if _, exists := a.albumArtistDisplay[albumKey][aaKey]; !exists {
		a.albumArtistDisplay[albumKey][aaKey] = tr.AlbumArtist
	}
	if a.albumExplicitAACount[albumKey] == 0 && len(a.albumArtistCounts[albumKey]) > 1 {
		alb.AlbumArtist = "Various Artists"
		return
	}
	bestKey := ""
	bestCnt := -1
	for k, c := range a.albumArtistCounts[albumKey] {
		if c > bestCnt || (c == bestCnt && len(k) < len(bestKey)) {
			bestKey = k
			bestCnt = c
		}
	}
	if bestKey != "" {
		alb.AlbumArtist = a.albumArtistDisplay[albumKey][bestKey]
		if identityIdx != nil {
			if _, mbid, found := identityIdx.Resolve(alb.AlbumArtist); found {
				alb.ArtistMBID = mbid
			}
		}
	}
}

func (a *LibraryAggregator) addArtistTrack(ctx context.Context, tr LibraryTrackRow, albumKey, artistMode string, identityIdx *matcher.ArtistIdentityIndex) {
	var artistNames []string
	if artistMode == "track_artists" {
		if a.splitCache == nil {
			a.splitCache = make(map[string][]string)
		}
		if cached, ok := a.splitCache[tr.ArtistCredit]; ok {
			artistNames = cached
		} else {
			artistNames = matcher.SplitCreditedArtists(ctx, tr.ArtistCredit, nil, nil, identityIdx)
			a.splitCache[tr.ArtistCredit] = artistNames
		}
		if len(artistNames) == 0 && strings.TrimSpace(tr.ArtistCredit) != "" {
			artistNames = []string{tr.ArtistCredit}
		}
	} else {
		artistNames = []string{tr.AlbumArtist}
	}
	seenInTrack := make(map[string]bool, len(artistNames))
	for _, rawName := range artistNames {
		artKey, canonName, mbid := a.resolveArtistKey(rawName, tr.ArtistMBID, identityIdx)
		if artKey == "" || seenInTrack[artKey] {
			continue
		}
		seenInTrack[artKey] = true
		art, ok := a.artistMap[artKey]
		if !ok {
			art = &LibraryArtistRow{
				Name:      canonName,
				MBID:      mbid,
				LastAdded: tr.LastAdded,
				CTime:     tr.CTime,
			}
			a.artistMap[artKey] = art
			a.artistAlbums[artKey] = make(map[string]bool)
		} else if art.MBID == "" && mbid != "" {
			art.MBID = mbid
		}
		art.TrackCount++
		a.artistAlbums[artKey][albumKey] = true
		art.AlbumCount = len(a.artistAlbums[artKey])
		if tr.LastAdded > art.LastAdded {
			art.LastAdded = tr.LastAdded
		}
		if tr.CTime > art.CTime {
			art.CTime = tr.CTime
		}
	}
}

func (a *LibraryAggregator) resolveArtistKey(rawName, trackArtistMBID string, identityIdx *matcher.ArtistIdentityIndex) (artKey, canonName, mbid string) {
	canonName = strings.TrimSpace(rawName)
	if canonName == "" {
		return "", "", ""
	}
	mbid = domain.NormalizeMBID(trackArtistMBID)
	if mbid == "" {
		if resolvedName, resolvedMBID, ok := identityIdx.Resolve(canonName); ok {
			canonName = resolvedName
			mbid = domain.NormalizeMBID(resolvedMBID)
		}
	}
	artKey = matcher.ArtistExactFoldKey(canonName)
	if artKey == "" {
		return "", "", ""
	}
	if mbid != "" {
		if existing, ok := a.artistMap[artKey]; ok && existing.MBID != "" && existing.MBID != mbid {
			artKey += "|mbid:" + mbid
		}
	}
	return artKey, canonName, mbid
}

func (a *LibraryAggregator) addGenreTrack(tr LibraryTrackRow, albumKey string) {
	for _, rawG := range strings.FieldsFunc(tr.Genres, func(r rune) bool { return r == ';' || r == ',' }) {
		gName := strings.TrimSpace(rawG)
		if gName == "" {
			continue
		}
		gk := strings.ToLower(gName)
		gRow, ok := a.genreMap[gk]
		if !ok {
			gRow = &LibraryGenreRow{Name: gName}
			a.genreMap[gk] = gRow
			a.genreAlbums[gk] = make(map[string]bool)
		}
		gRow.TrackCount++
		a.genreAlbums[gk][albumKey] = true
		gRow.AlbumCount = len(a.genreAlbums[gk])
	}
}

// BuildSorted returns sorted album, artist, and genre slices for the query.
func (a *LibraryAggregator) BuildSorted(q LibraryQuery) ([]LibraryAlbumRow, []LibraryArtistRow, []LibraryGenreRow) {
	albums := make([]LibraryAlbumRow, 0, len(a.albumMap))
	for _, alb := range a.albumMap {
		if matchesQueryFold(q.Query, alb.Title, alb.AlbumArtist) {
			albums = append(albums, *alb)
		}
	}
	artists := make([]LibraryArtistRow, 0, len(a.artistMap))
	for _, art := range a.artistMap {
		if matchesQueryFold(q.Query, art.Name) {
			artists = append(artists, *art)
		}
	}
	genres := make([]LibraryGenreRow, 0, len(a.genreMap))
	for _, g := range a.genreMap {
		genres = append(genres, *g)
	}
	SortLibraryAlbums(albums, q.Sort, q.Dir)
	sortLibraryArtists(artists, q.Sort, q.Dir)
	sort.Slice(genres, func(i, j int) bool {
		if genres[i].TrackCount != genres[j].TrackCount {
			return genres[i].TrackCount > genres[j].TrackCount
		}
		return cmpFold(genres[i].Name, genres[j].Name) < 0
	})
	return albums, artists, genres
}
