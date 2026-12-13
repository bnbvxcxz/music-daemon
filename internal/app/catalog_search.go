package app

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

// GetSearch performs a local or remote catalog search.
func (b *StoreBackend) GetSearch(ctx context.Context, rawQuery string) (SearchView, error) {
	ctx = httpclient.WithInteractivePriority(ctx)
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return SearchView{Status: "idle", Scope: "local"}, nil
	}
	if localView, ok := b.resolveSearchMBIDLocal(ctx, q); ok {
		return localView, nil
	}
	view := b.loadCachedSearchView(ctx, q)
	if libView, err := b.GetLibrary(ctx, LibraryQuery{Query: q, Tab: "overview", Sort: "album", Dir: "asc"}); err == nil {
		view.LocalAlbums = libView.Albums
		view.LocalArtists = libView.Artists
		view.LocalTracks = libView.Tracks
	}
	view.LocalMatches = b.buildLocalSearchMatchMap(ctx)
	view.Query = q
	return view, nil
}

func parseSearchMBIDQuery(raw string) (domain.TypedMBID, bool, bool) {
	if typed, ok := domain.ParseTypedMBID(raw); ok {
		return typed, true, false
	}
	if domain.IsValidMBID(raw) {
		return domain.TypedMBID{MBID: domain.NormalizeMBID(raw)}, false, true
	}
	return domain.TypedMBID{}, false, false
}

func (b *StoreBackend) resolveSearchMBIDLocal(ctx context.Context, raw string) (SearchView, bool) {
	typed, hasKind, isBare := parseSearchMBIDQuery(raw)
	if !hasKind && !isBare {
		return SearchView{}, false
	}
	if !b.st.HasDB() {
		return SearchView{}, false
	}
	mbid := typed.MBID
	if hasKind {
		return b.resolveTypedMBIDLocal(ctx, raw, typed)
	}
	// Bare UUID: check local release_group, release, artist, recording in order.
	for _, kind := range []domain.MBIDKind{domain.MBIDKindReleaseGroup, domain.MBIDKindRelease, domain.MBIDKindArtist, domain.MBIDKindRecording} {
		if view, ok := b.resolveTypedMBIDLocal(ctx, raw, domain.TypedMBID{Kind: kind, MBID: mbid}); ok {
			return view, true
		}
	}
	return SearchView{}, false
}

func (b *StoreBackend) resolveTypedMBIDLocal(ctx context.Context, raw string, typed domain.TypedMBID) (SearchView, bool) {
	mbid := typed.MBID
	switch typed.Kind {
	case domain.MBIDKindReleaseGroup:
		if rg, ok, err := b.st.Artists().GetReleaseGroup(ctx, mbid); err == nil && ok {
			target := "/release-groups/mbz/" + mbid
			return SearchView{
				Query: raw, Status: "ready", ExactTargetURL: target,
				Result: mb.CatalogSearchResult{
					Query:     raw,
					TopResult: &mb.CatalogHit{Kind: "album", MBID: mbid, Title: rg.Title, Subtitle: "In Library"},
				},
			}, true
		}
	case domain.MBIDKindRelease:
		if tracks, err := b.st.Tracks().ListTracksByReleaseMBID(ctx, mbid); err == nil && len(tracks) > 0 {
			target := "/releases/mbz/" + mbid
			if domain.IsValidMBID(tracks[0].ReleaseGroupMBID) {
				target = "/release-groups/mbz/" + tracks[0].ReleaseGroupMBID + "?release=" + mbid
			}
			return SearchView{
				Query: raw, Status: "ready", ExactTargetURL: target,
				Result: mb.CatalogSearchResult{
					Query:     raw,
					TopResult: &mb.CatalogHit{Kind: "release", MBID: mbid, Title: tracks[0].AlbumTitle, Subtitle: domain.FirstNonEmpty(tracks[0].AlbumArtist, tracks[0].ArtistCredit)},
				},
			}, true
		}
	case domain.MBIDKindArtist:
		if art, ok, err := b.st.Artists().GetArtist(ctx, mbid); err == nil && ok {
			target := "/artists/mbz/" + mbid
			return SearchView{
				Query: raw, Status: "ready", ExactTargetURL: target,
				Result: mb.CatalogSearchResult{
					Query:     raw,
					TopResult: &mb.CatalogHit{Kind: "artist", MBID: mbid, Title: art.Name, Subtitle: "In Library"},
				},
			}, true
		}
	case domain.MBIDKindRecording:
		if tr, ok, err := b.st.Tracks().FindOwnedByRecording(ctx, mbid); err == nil && ok {
			target := fmt.Sprintf("/albums/local/%d", tr.ID)
			if domain.IsValidMBID(tr.ReleaseGroupMBID) && domain.IsValidMBID(tr.ReleaseMBID) {
				target = "/release-groups/mbz/" + tr.ReleaseGroupMBID + "?release=" + tr.ReleaseMBID
			} else if domain.IsValidMBID(tr.ReleaseMBID) {
				target = "/releases/mbz/" + tr.ReleaseMBID
			}
			return SearchView{
				Query: raw, Status: "ready", ExactTargetURL: target,
				Result: mb.CatalogSearchResult{
					Query:     raw,
					TopResult: &mb.CatalogHit{Kind: "recording", MBID: mbid, Title: tr.TrackTitle, Subtitle: tr.ArtistCredit},
				},
			}, true
		}
	}
	return SearchView{}, false
}

// ResolveSearchMBIDRemote synchronously probes MusicBrainz for a pasted MBID or URL.
func (b *StoreBackend) ResolveSearchMBIDRemote(ctx context.Context, raw string) (SearchView, bool) {
	ctx = httpclient.WithInteractivePriority(ctx)
	typed, hasKind, isBare := parseSearchMBIDQuery(raw)
	if !hasKind && !isBare {
		return SearchView{}, false
	}
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return SearchView{}, false
	}
	var kinds []domain.MBIDKind
	if hasKind {
		kinds = []domain.MBIDKind{typed.Kind}
	} else {
		kinds = []domain.MBIDKind{domain.MBIDKindReleaseGroup, domain.MBIDKindRelease, domain.MBIDKindArtist, domain.MBIDKindRecording}
	}
	for _, kind := range kinds {
		if view, ok := b.probeSearchMBIDKind(ctx, fetcher, raw, domain.TypedMBID{Kind: kind, MBID: typed.MBID}); ok {
			key := strings.ToLower(strings.TrimSpace(raw))
			b.mu.Lock()
			b.searchCache.Set(key, view)
			b.searchState[key] = view
			b.mu.Unlock()
			return view, true
		}
	}
	return SearchView{}, false
}

func (b *StoreBackend) probeSearchMBIDKind(ctx context.Context, fetcher CatalogFetcher, raw string, typed domain.TypedMBID) (SearchView, bool) {
	switch typed.Kind {
	case domain.MBIDKindReleaseGroup:
		rels, err := fetcher.GetReleaseGroupReleases(ctx, typed.MBID)
		if err != nil || len(rels) == 0 {
			return SearchView{}, false
		}
		target := "/release-groups/mbz/" + typed.MBID
		return SearchView{
			Query: raw, Status: "ready", ExactTargetURL: target,
			Result: mb.CatalogSearchResult{
				Query:     raw,
				TopResult: &mb.CatalogHit{Kind: "album", MBID: typed.MBID, Title: rels[0].Title, Subtitle: rels[0].ArtistCredit},
				Albums:    []mb.ReleaseGroupHit{{MBID: typed.MBID, Title: rels[0].Title, ArtistName: rels[0].ArtistCredit, FirstReleaseDate: rels[0].ReleaseDate}},
			},
		}, true
	case domain.MBIDKindRelease:
		rel, err := fetcher.GetRelease(ctx, typed.MBID)
		if err != nil || !domain.IsValidMBID(rel.MBID) {
			return SearchView{}, false
		}
		target := "/releases/mbz/" + rel.MBID
		if domain.IsValidMBID(rel.ReleaseGroupMBID) {
			target = "/release-groups/mbz/" + rel.ReleaseGroupMBID + "?release=" + rel.MBID
		}
		return SearchView{
			Query: raw, Status: "ready", ExactTargetURL: target,
			Result: mb.CatalogSearchResult{
				Query:     raw,
				TopResult: &mb.CatalogHit{Kind: "release", MBID: rel.MBID, Title: rel.Title, Subtitle: rel.ArtistCredit},
			},
		}, true
	case domain.MBIDKindArtist:
		prof, err := fetcher.GetArtistProfile(ctx, typed.MBID)
		if err != nil || !domain.IsValidMBID(prof.MBID) {
			return SearchView{}, false
		}
		target := "/artists/mbz/" + prof.MBID
		return SearchView{
			Query: raw, Status: "ready", ExactTargetURL: target,
			Result: mb.CatalogSearchResult{
				Query:     raw,
				TopResult: &mb.CatalogHit{Kind: "artist", MBID: prof.MBID, Title: prof.Name, Subtitle: strings.TrimSpace(prof.Type + " " + prof.Disambiguation)},
				Artists:   []mb.ArtistSearchHit{{MBID: prof.MBID, Name: prof.Name, Type: prof.Type, Disambiguation: prof.Disambiguation, Country: prof.Country}},
			},
		}, true
	case domain.MBIDKindRecording:
		rf, ok := fetcher.(RecordingFetcher)
		if !ok {
			return SearchView{}, false
		}
		tr, err := rf.GetRecording(ctx, typed.MBID)
		if err != nil || !domain.IsValidMBID(tr.RecordingMBID) {
			return SearchView{}, false
		}
		return SearchView{
			Query: raw, Status: "ready",
			Result: mb.CatalogSearchResult{
				Query:      raw,
				TopResult:  &mb.CatalogHit{Kind: "recording", MBID: tr.RecordingMBID, Title: tr.Title, Subtitle: tr.ArtistCredit},
				Recordings: []mb.RecordingSearchHit{{MBID: tr.RecordingMBID, Title: tr.Title, ArtistName: tr.ArtistCredit, DurationMS: tr.DurationMS}},
			},
		}, true
	}
	return SearchView{}, false
}

func (b *StoreBackend) loadCachedSearchView(ctx context.Context, q string) SearchView {
	key := strings.ToLower(q)
	b.mu.RLock()
	if cached, ok := b.searchCache.Get(key); ok {
		b.mu.RUnlock()
		return cached
	}
	if st, ok := b.searchState[key]; ok {
		b.mu.RUnlock()
		return st
	}
	b.mu.RUnlock()

	var persisted SearchView
	if ok, _ := b.getCachedStateJSON(ctx, "mb_search:"+key, 24*time.Hour, &persisted); ok && persisted.Status == "ready" && persisted.Error == "" {
		b.mu.Lock()
		b.searchCache.Set(key, persisted)
		b.searchState[key] = persisted
		b.mu.Unlock()
		return persisted
	}
	return SearchView{Query: q, Status: "idle"}
}

func (b *StoreBackend) buildLocalSearchMatchMap(ctx context.Context) map[string]string {
	localMap := make(map[string]string)
	allLib, err := b.GetLibrary(ctx, LibraryQuery{Tab: "overview", Sort: "album", Dir: "asc"})
	if err != nil {
		return localMap
	}
	for _, a := range allLib.Artists {
		urlTarget := "/library?tab=albums&q=" + url.QueryEscape(a.Name)
		if a.MBID != "" {
			localMap["artist_mbid:"+domain.NormalizeMBID(a.MBID)] = "/artists/mbz/" + a.MBID
			urlTarget = "/artists/mbz/" + a.MBID
		}
		registerSearchAliases(localMap, "artist:", a.Name, urlTarget)
	}
	for _, al := range allLib.Albums {
		if al.ReleaseMBID != "" {
			localMap["rel_mbid:"+domain.NormalizeMBID(al.ReleaseMBID)] = al.DetailURL
		}
		registerSearchAliases(localMap, "album:", al.Title, al.DetailURL)
	}
	return localMap
}

func registerSearchAliases(dst map[string]string, prefix, name, target string) {
	if n := matcher.NormalizeText(name); n != "" {
		dst[prefix+n] = target
	}
	if f := domain.FoldSearchText(name); f != "" {
		dst[prefix+f] = target
	}
	if r := matcher.NormalizeText(matcher.KanaToRomaji(name)); r != "" {
		dst[prefix+r] = target
	}
}

// RefreshSearch implements RefreshSearch.
func (b *StoreBackend) RefreshSearch(_ context.Context, rawQuery string) error {
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return nil
	}
	key := strings.ToLower(q)
	b.mu.Lock()
	fetcher := b.catalog
	prev, hasPrev := b.searchCache.Get(key)
	if !hasPrev {
		prev = b.searchState[key]
	}
	if fetcher == nil {
		b.searchState[key] = SearchView{Query: q, Status: "error", Error: "catalog search client not configured"}
		b.mu.Unlock()
		return nil
	}
	if prev.Status == "loading" && b.isStillLoading("search:"+key) {
		b.mu.Unlock()
		return nil
	}
	b.setLoadingNow("search:"+key, time.Now())
	b.searchState[key] = SearchView{Query: q, Status: "loading", UpdatedAt: prev.UpdatedAt, Result: prev.Result}
	b.mu.Unlock()

	b.goTracked(func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), remoteFetchTimeout)
		defer cancel()
		if view, ok := b.ResolveSearchMBIDRemote(ctx, q); ok {
			if view.Status == "ready" && view.Error == "" {
				_ = b.setStateJSON(context.Background(), "mb_search:"+key, view)
			}
			return
		}
		res, err := fetcher.SearchCatalog(ctx, q)

		b.mu.Lock()
		defer b.mu.Unlock()
		if err != nil {
			log.Printf("WARN mb search %q failed: %v", q, err)
			b.searchState[key] = SearchView{
				Query: q, Status: "error", UpdatedAt: prev.UpdatedAt, Error: err.Error(), Result: prev.Result,
			}
			return
		}
		view := SearchView{
			Query:     q,
			Status:    "ready",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Result:    res,
		}
		b.searchCache.Set(key, view)
		b.searchState[key] = view
		pruneStateMap(b.searchState, remoteCacheCapacity, key)
		_ = b.setStateJSON(context.Background(), "mb_search:"+key, view)
	})
	return nil
}

// GetArtistDetail implements GetArtistDetail.
