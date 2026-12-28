package app

import (
	"net/url"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

func normSearchKey(s string) string {
	return matcher.NormalizeText(s)
}

func normSearchRomaji(s string) string {
	return matcher.NormalizeText(matcher.KanaToRomaji(s))
}

func normPairKey(a, b string) string {
	na, nb := normSearchKey(a), normSearchKey(b)
	if na == "" && nb == "" {
		return ""
	}
	return na + "|" + nb
}

func normPairRomajiKey(a, b string) string {
	na, nb := normSearchRomaji(a), normSearchRomaji(b)
	if na == "" && nb == "" {
		return ""
	}
	return na + "|" + nb
}

func normTripleKey(a, b, c string) string {
	na, nb, nc := normSearchKey(a), normSearchKey(b), normSearchKey(c)
	if na == "" && nc == "" {
		return ""
	}
	return na + "|" + nb + "|" + nc
}

func normTripleRomajiKey(a, b, c string) string {
	na, nb, nc := normSearchRomaji(a), normSearchRomaji(b), normSearchRomaji(c)
	if na == "" && nc == "" {
		return ""
	}
	return na + "|" + nb + "|" + nc
}

// MergeUnifiedSearch combines local library matches and remote MusicBrainz hits
// into unified lists, deduplicating by MBID first and normalized metadata second,
// always preserving local library items when a match occurs.
func MergeUnifiedSearch(view *SearchView) {
	if view == nil {
		return
	}
	view.UnifiedArtists = MergeUnifiedArtists(view)
	view.UnifiedAlbums = mergeUnifiedAlbums(view)
	view.UnifiedTracks = mergeUnifiedTracks(view)
}

// MergeUnifiedArtists merges local and remote artist search hits.
func MergeUnifiedArtists(view *SearchView) []UnifiedArtistHit {
	isLocalScope := strings.EqualFold(strings.TrimSpace(view.Scope), "local")
	byMBID := make(map[string]int, len(view.LocalArtists))
	byName := make(map[string]int, len(view.LocalArtists)*2)
	artists := make([]UnifiedArtistHit, 0, len(view.LocalArtists)+len(view.Result.Artists))

	for _, la := range view.LocalArtists {
		mbid := domain.NormalizeMBID(la.MBID)
		detailURL := "/artists/local?name=" + url.QueryEscape(la.Name)
		if !isLocalScope && mbid != "" {
			detailURL = "/artists/mbz/" + mbid
		}
		idx := len(artists)
		artists = append(artists, UnifiedArtistHit{
			MBID:       mbid,
			Name:       la.Name,
			InLibrary:  true,
			DetailURL:  detailURL,
			AlbumCount: la.AlbumCount,
			TrackCount: la.TrackCount,
		})
		if mbid != "" {
			byMBID[mbid] = idx
		}
		if k := normSearchKey(la.Name); k != "" {
			byName[k] = idx
		}
		if rk := normSearchRomaji(la.Name); rk != "" {
			if _, exists := byName[rk]; !exists {
				byName[rk] = idx
			}
		}
	}
	if isLocalScope {
		return artists
	}

	for _, ra := range view.Result.Artists {
		mbid := domain.NormalizeMBID(ra.MBID)
		idx := lookupArtistHitIdx(mbid, ra.Name, byMBID, byName)
		if idx >= 0 {
			enrichLocalArtistHit(&artists[idx], idx, mbid, ra, byMBID)
			continue
		}
		newIdx := len(artists)
		artists = append(artists, UnifiedArtistHit{
			MBID:           mbid,
			Name:           ra.Name,
			Type:           ra.Type,
			Disambiguation: ra.Disambiguation,
			Country:        ra.Country,
			InLibrary:      false,
			DetailURL:      "/artists/mbz/" + mbid,
		})
		if mbid != "" {
			byMBID[mbid] = newIdx
		}
		if k := normSearchKey(ra.Name); k != "" {
			byName[k] = newIdx
		}
	}
	return artists
}

func lookupArtistHitIdx(mbid, name string, byMBID, byName map[string]int) int {
	if mbid != "" {
		if i, ok := byMBID[mbid]; ok {
			return i
		}
	}
	if k := normSearchKey(name); k != "" {
		if i, ok := byName[k]; ok {
			return i
		}
	}
	if rk := normSearchRomaji(name); rk != "" {
		if i, ok := byName[rk]; ok {
			return i
		}
	}
	return -1
}

func enrichLocalArtistHit(hit *UnifiedArtistHit, idx int, mbid string, ra mb.ArtistSearchHit, byMBID map[string]int) {
	if !hit.InLibrary {
		return
	}
	if hit.MBID == "" && mbid != "" {
		hit.MBID = mbid
		hit.DetailURL = "/artists/mbz/" + mbid
		byMBID[mbid] = idx // keep map populated for subsequent hits
	}
	if hit.Type == "" {
		hit.Type = ra.Type
	}
	if hit.Disambiguation == "" {
		hit.Disambiguation = ra.Disambiguation
	}
	if hit.Country == "" {
		hit.Country = ra.Country
	}
}

func buildLocalUnifiedAlbumHit(al LibraryAlbumRow, isLocalScope bool) UnifiedAlbumHit {
	mbid := domain.NormalizeMBID(al.ReleaseMBID)
	yearStr := ""
	if al.Year > 0 {
		yearStr = strings.TrimSpace(strconvItoa(al.Year))
	}
	detailURL := al.DetailURL
	if detailURL == "" {
		detailURL = localAlbumURL(al.FirstTrackID)
	}
	if !isLocalScope && al.RemoteDetailURL != "" {
		detailURL = al.RemoteDetailURL
	}
	return UnifiedAlbumHit{
		MBID:             mbid,
		ReleaseGroupMBID: domain.NormalizeMBID(al.ReleaseGroupMBID),
		ArtistMBID:       domain.NormalizeMBID(al.ArtistMBID),
		Title:            al.Title,
		ArtistName:       al.AlbumArtist,
		PrimaryType:      "Album",
		FirstReleaseDate: yearStr,
		CoverURL:         al.CoverURL,
		DetailURL:        detailURL,
		LocalDetailURL:   localAlbumURL(al.FirstTrackID),
		InLibrary:        true,
		StatusLabel:      "In Library",
		Quality:          al.Quality,
		TrackCount:       al.TrackCount,
		FirstTrackID:     al.FirstTrackID,
		ReadOnly:         al.ReadOnly,
	}
}

func mergeUnifiedAlbums(view *SearchView) []UnifiedAlbumHit {
	isLocalScope := strings.EqualFold(strings.TrimSpace(view.Scope), "local")
	byMBID := make(map[string]int, len(view.LocalAlbums))
	byPair := make(map[string]int, len(view.LocalAlbums)*2)
	albums := make([]UnifiedAlbumHit, 0, len(view.LocalAlbums)+len(view.Result.Albums)+len(view.Result.SinglesEPs))

	for _, al := range view.LocalAlbums {
		hit := buildLocalUnifiedAlbumHit(al, isLocalScope)
		idx := len(albums)
		albums = append(albums, hit)
		if hit.MBID != "" {
			byMBID[hit.MBID] = idx
		}
		if pk := normPairKey(al.AlbumArtist, al.Title); pk != "" {
			byPair[pk] = idx
		}
		if rpk := normPairRomajiKey(al.AlbumArtist, al.Title); rpk != "" {
			if _, exists := byPair[rpk]; !exists {
				byPair[rpk] = idx
			}
		}
	}
	if isLocalScope {
		return albums
	}

	for _, rg := range append(append([]mb.ReleaseGroupHit(nil), view.Result.Albums...), view.Result.SinglesEPs...) {
		mbid := domain.NormalizeMBID(rg.MBID)
		idx := lookupAlbumHitIdx(mbid, rg.ArtistName, rg.Title, byMBID, byPair)
		if idx >= 0 {
			mergeMatchedLocalAlbum(&albums[idx], rg, mbid, idx, byMBID)
			continue
		}
		newIdx := len(albums)
		albums = append(albums, UnifiedAlbumHit{
			MBID:             mbid,
			ReleaseGroupMBID: mbid,
			ArtistMBID:       domain.NormalizeMBID(rg.ArtistMBID),
			Title:            rg.Title,
			ArtistName:       rg.ArtistName,
			PrimaryType:      rg.PrimaryType,
			FirstReleaseDate: rg.FirstReleaseDate,
			DetailURL:        "/release-groups/mbz/" + mbid,
			InLibrary:        false,
			StatusLabel:      "Missing",
		})
		if mbid != "" {
			byMBID[mbid] = newIdx
		}
		if pk := normPairKey(rg.ArtistName, rg.Title); pk != "" {
			byPair[pk] = newIdx
		}
	}
	return albums
}

func mergeMatchedLocalAlbum(hit *UnifiedAlbumHit, rg mb.ReleaseGroupHit, mbid string, idx int, byMBID map[string]int) {
	if !hit.InLibrary {
		return
	}
	if hit.MBID == "" && mbid != "" {
		hit.MBID = mbid
		byMBID[mbid] = idx
	}
	if rg.PrimaryType != "" {
		hit.PrimaryType = rg.PrimaryType
	}
	if hit.ReleaseGroupMBID == "" && mbid != "" {
		hit.ReleaseGroupMBID = mbid
	}
}

func lookupAlbumHitIdx(mbid, artist, title string, byMBID, byPair map[string]int) int {
	if mbid != "" {
		if i, ok := byMBID[mbid]; ok {
			return i
		}
	}
	if pk := normPairKey(artist, title); pk != "" {
		if i, ok := byPair[pk]; ok {
			return i
		}
	}
	if rpk := normPairRomajiKey(artist, title); rpk != "" {
		if i, ok := byPair[rpk]; ok {
			return i
		}
	}
	return -1
}

func mergeUnifiedTracks(view *SearchView) []UnifiedTrackHit {
	isLocalScope := strings.EqualFold(strings.TrimSpace(view.Scope), "local")
	byMBID := make(map[string]int, len(view.LocalTracks))
	byTriple := make(map[string]int, len(view.LocalTracks)*2)
	byPair := make(map[string]int, len(view.LocalTracks)*2)
	tracks := make([]UnifiedTrackHit, 0, len(view.LocalTracks)+len(view.Result.Recordings))

	for _, lt := range view.LocalTracks {
		recMBID := domain.NormalizeMBID(lt.RecordingMBID)
		idx := len(tracks)
		tracks = append(tracks, UnifiedTrackHit{
			ID:               lt.ID,
			MBID:             recMBID,
			ReleaseMBID:      domain.NormalizeMBID(lt.ReleaseMBID),
			ReleaseGroupMBID: domain.NormalizeMBID(lt.ReleaseGroupMBID),
			Title:            lt.Title,
			ArtistName:       lt.ArtistCredit,
			AlbumTitle:       lt.AlbumTitle,
			DurationMS:       lt.DurationMS,
			QualityLabel:     lt.QualityLabel,
			ReadOnly:         lt.ReadOnly,
			InLibrary:        true,
		})
		if recMBID != "" {
			byMBID[recMBID] = idx
		}
		if tk := normTripleKey(lt.ArtistCredit, lt.AlbumTitle, lt.Title); tk != "" {
			byTriple[tk] = idx
		}
		if rtk := normTripleRomajiKey(lt.ArtistCredit, lt.AlbumTitle, lt.Title); rtk != "" {
			if _, exists := byTriple[rtk]; !exists {
				byTriple[rtk] = idx
			}
		}
		if pk := normPairKey(lt.ArtistCredit, lt.Title); pk != "" {
			if _, exists := byPair[pk]; !exists {
				byPair[pk] = idx
			}
		}
	}
	if isLocalScope {
		return tracks
	}

	for _, rr := range view.Result.Recordings {
		mbid := domain.NormalizeMBID(rr.MBID)
		idx := lookupTrackHitIdx(mbid, rr, byMBID, byTriple, byPair)
		if idx >= 0 {
			if tracks[idx].InLibrary && tracks[idx].MBID == "" && mbid != "" {
				tracks[idx].MBID = mbid
				byMBID[mbid] = idx
			}
			continue
		}
		newIdx := len(tracks)
		tracks = append(tracks, UnifiedTrackHit{
			MBID:             mbid,
			ReleaseMBID:      domain.NormalizeMBID(rr.ReleaseMBID),
			ReleaseGroupMBID: domain.NormalizeMBID(rr.ReleaseGroupMBID),
			Title:            rr.Title,
			ArtistName:       rr.ArtistName,
			AlbumTitle:       rr.ReleaseTitle,
			DurationMS:       rr.DurationMS,
			InLibrary:        false,
		})
		if mbid != "" {
			byMBID[mbid] = newIdx
		}
		if tk := normTripleKey(rr.ArtistName, rr.ReleaseTitle, rr.Title); tk != "" {
			byTriple[tk] = newIdx
		}
	}
	return tracks
}

func lookupTrackHitIdx(mbid string, rr mb.RecordingSearchHit, byMBID, byTriple, byPair map[string]int) int {
	if mbid != "" {
		if i, ok := byMBID[mbid]; ok {
			return i
		}
	}
	if tk := normTripleKey(rr.ArtistName, rr.ReleaseTitle, rr.Title); tk != "" {
		if i, ok := byTriple[tk]; ok {
			return i
		}
	}
	if rtk := normTripleRomajiKey(rr.ArtistName, rr.ReleaseTitle, rr.Title); rtk != "" {
		if i, ok := byTriple[rtk]; ok {
			return i
		}
	}
	if strings.TrimSpace(rr.ReleaseTitle) == "" {
		if pk := normPairKey(rr.ArtistName, rr.Title); pk != "" {
			if i, ok := byPair[pk]; ok {
				return i
			}
		}
	}
	return -1
}

// Package web provides unified local-first and remote MusicBrainz search merging.
func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
