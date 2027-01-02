package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

// HumanMBError formats MusicBrainz upstream errors into concise user-facing messages.
func HumanMBError(err error) string {
	return mb.HumanError(err)
}

// GetSearch performs a local or remote catalog search.
func (b *StoreBackend) GetSearch(ctx context.Context, rawQuery string) (SearchView, error) {
	ctx = httpclient.WithInteractivePriority(ctx)
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return SearchView{Status: "idle", Scope: "local"}, nil
	}
	qCtx, qCancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer qCancel()
	if localView, ok := b.resolveSearchMBIDLocal(qCtx, q); ok {
		return localView, nil
	}
	view := b.loadCachedSearchView(qCtx, q)
	if libView, err := b.GetLibrary(qCtx, LibraryQuery{Query: q, Tab: "search", Sort: "album", Dir: "asc"}); err == nil {
		view.LocalAlbums = libView.Albums
		view.LocalArtists = libView.Artists
		view.LocalTracks = libView.Tracks
	}
	if len(view.LocalArtists) == 0 && (strings.Contains(q, " ") || matcher.CrossScriptArtistKey(q) != strings.ReplaceAll(domain.FoldSearchText(q), " ", "")) {
		view.LocalArtists = b.fuzzyMatchLocalArtists(qCtx, q)
	}
	view.Query = q
	return view, nil
}

func (b *StoreBackend) fuzzyMatchLocalArtists(ctx context.Context, q string) []LibraryArtistRow {
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	qKey := matcher.CrossScriptArtistKey(q)
	qFold := domain.FoldSearchText(q)
	if qKey == "" && qFold == "" {
		return nil
	}
	rows, _, err := b.st.Tracks().ListArtistsPage(ctx, store.ArtistPageQuery{
		Sort:  "name",
		Dir:   "asc",
		Limit: 500,
	})
	if err != nil || len(rows) == 0 {
		return nil
	}
	var out []LibraryArtistRow
	for _, r := range rows {
		nKey := matcher.CrossScriptArtistKey(r.Name)
		nFold := domain.FoldSearchText(r.Name)
		matched := matcher.ArtistNamesEquivalent(q, r.Name) ||
			(qKey != "" && nKey != "" && (strings.Contains(nKey, qKey) || strings.Contains(qKey, nKey) || matcher.KeySimilarity(qKey, nKey) >= 0.72)) ||
			(qFold != "" && nFold != "" && matcher.KeySimilarity(qFold, nFold) >= 0.75)
		if !matched {
			continue
		}
		out = append(out, LibraryArtistRow{
			Name:       r.Name,
			AlbumCount: r.AlbumCount,
			TrackCount: r.TrackCount,
		})
		if len(out) >= 24 {
			break
		}
	}
	return out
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
	// Bare UUID: check local release_group, release, recording, artist in order.
	for _, kind := range []domain.MBIDKind{domain.MBIDKindReleaseGroup, domain.MBIDKindRelease, domain.MBIDKindRecording, domain.MBIDKindArtist} {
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
	view, ok, _ := b.resolveSearchMBIDRemote(ctx, raw)
	return view, ok
}

func isMBNotFound(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		return se.StatusCode == http.StatusNotFound
	}
	return false
}

func (b *StoreBackend) resolveSearchMBIDRemote(ctx context.Context, raw string) (SearchView, bool, error) {
	ctx = WithMBMaxBusyRetries(httpclient.WithInteractivePriority(ctx), 1)
	typed, hasKind, isBare := parseSearchMBIDQuery(raw)
	if !hasKind && !isBare {
		return SearchView{}, false, nil
	}
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return SearchView{}, false, nil
	}
	var kinds []domain.MBIDKind
	if hasKind {
		kinds = []domain.MBIDKind{typed.Kind}
	} else {
		kinds = []domain.MBIDKind{domain.MBIDKindReleaseGroup, domain.MBIDKindRelease, domain.MBIDKindRecording, domain.MBIDKindArtist}
	}
	for _, kind := range kinds {
		view, ok, err := b.probeSearchMBIDKind(ctx, fetcher, raw, domain.TypedMBID{Kind: kind, MBID: typed.MBID})
		if ok {
			key := strings.ToLower(strings.TrimSpace(raw))
			b.cat.searches.Set(key, view)
			return view, true, nil
		}
		if err != nil {
			// Stop probing remaining kinds on upstream errors (429/503/timeout) instead of reporting not found.
			return SearchView{}, false, err
		}
	}
	return SearchView{}, false, nil
}

func fetchArtistBasicOrProfile(ctx context.Context, fetcher CatalogFetcher, mbid string) (mb.ArtistProfile, error) {
	if bf, ok := fetcher.(interface {
		GetArtistBasic(ctx context.Context, mbid string) (mb.ArtistProfile, error)
	}); ok {
		return bf.GetArtistBasic(ctx, mbid)
	}
	return fetcher.GetArtistProfile(ctx, mbid)
}

func (b *StoreBackend) probeSearchMBIDKind(ctx context.Context, fetcher CatalogFetcher, raw string, typed domain.TypedMBID) (SearchView, bool, error) {
	switch typed.Kind {
	case domain.MBIDKindReleaseGroup:
		rels, err := fetcher.GetReleaseGroupReleases(ctx, typed.MBID)
		if err != nil {
			if isMBNotFound(err) {
				return SearchView{}, false, nil
			}
			return SearchView{}, false, err
		}
		if len(rels) == 0 {
			return SearchView{}, false, nil
		}
		target := "/release-groups/mbz/" + typed.MBID
		return SearchView{
			Query: raw, Status: "ready", ExactTargetURL: target,
			Result: mb.CatalogSearchResult{
				Query:     raw,
				TopResult: &mb.CatalogHit{Kind: "album", MBID: typed.MBID, Title: rels[0].Title, Subtitle: rels[0].ArtistCredit},
				Albums:    []mb.ReleaseGroupHit{{MBID: typed.MBID, Title: rels[0].Title, ArtistName: rels[0].ArtistCredit, FirstReleaseDate: rels[0].ReleaseDate}},
			},
		}, true, nil
	case domain.MBIDKindRelease:
		rel, err := fetcher.GetRelease(ctx, typed.MBID)
		if err != nil {
			if isMBNotFound(err) {
				return SearchView{}, false, nil
			}
			return SearchView{}, false, err
		}
		if !domain.IsValidMBID(rel.MBID) {
			return SearchView{}, false, nil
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
		}, true, nil
	case domain.MBIDKindArtist:
		prof, err := fetchArtistBasicOrProfile(ctx, fetcher, typed.MBID)
		if err != nil {
			if isMBNotFound(err) {
				return SearchView{}, false, nil
			}
			return SearchView{}, false, err
		}
		if !domain.IsValidMBID(prof.MBID) {
			return SearchView{}, false, nil
		}
		target := "/artists/mbz/" + prof.MBID
		return SearchView{
			Query: raw, Status: "ready", ExactTargetURL: target,
			Result: mb.CatalogSearchResult{
				Query:     raw,
				TopResult: &mb.CatalogHit{Kind: "artist", MBID: prof.MBID, Title: prof.Name, Subtitle: strings.TrimSpace(prof.Type + " " + prof.Disambiguation)},
				Artists:   []mb.ArtistSearchHit{{MBID: prof.MBID, Name: prof.Name, Type: prof.Type, Disambiguation: prof.Disambiguation, Country: prof.Country}},
			},
		}, true, nil
	case domain.MBIDKindRecording:
		rf, ok := fetcher.(RecordingFetcher)
		if !ok {
			return SearchView{}, false, nil
		}
		tr, err := rf.GetRecording(ctx, typed.MBID)
		if err != nil {
			if isMBNotFound(err) {
				return SearchView{}, false, nil
			}
			return SearchView{}, false, err
		}
		if !domain.IsValidMBID(tr.RecordingMBID) {
			return SearchView{}, false, nil
		}
		return SearchView{
			Query: raw, Status: "ready",
			Result: mb.CatalogSearchResult{
				Query:      raw,
				TopResult:  &mb.CatalogHit{Kind: "recording", MBID: tr.RecordingMBID, Title: tr.Title, Subtitle: tr.ArtistCredit},
				Recordings: []mb.RecordingSearchHit{{MBID: tr.RecordingMBID, Title: tr.Title, ArtistName: tr.ArtistCredit, DurationMS: tr.DurationMS}},
			},
		}, true, nil
	}
	return SearchView{}, false, nil
}

func (b *StoreBackend) loadCachedSearchView(ctx context.Context, q string) SearchView {
	key := strings.ToLower(q)
	if cached, ok := b.cat.searches.Get(key); ok {
		return cached
	}

	var persisted SearchView
	if ok, _ := b.getCachedStateJSON(ctx, "mb_search:"+key, 24*time.Hour, &persisted); ok && persisted.Status == "ready" && persisted.Error == "" {
		b.cat.searches.Set(key, persisted)
		return persisted
	}
	return SearchView{Query: q, Status: "idle"}
}

// ArtistSearcher is optionally implemented by CatalogFetcher backends that support lightweight artist-only search.
type ArtistSearcher interface {
	SearchArtists(ctx context.Context, query string, limit int) ([]mb.ArtistSearchHit, error)
}

// SearchArtistCandidates performs a lightweight artist-only MusicBrainz lookup with interactive priority.
func (b *StoreBackend) SearchArtistCandidates(ctx context.Context, query string, limit int) ([]mb.ArtistSearchHit, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return nil, fmt.Errorf("catalog search client not configured")
	}
	as, ok := fetcher.(ArtistSearcher)
	if !ok {
		return nil, nil
	}
	sCtx := WithMBMaxBusyRetries(httpclient.WithInteractivePriority(ctx), 1)
	return as.SearchArtists(sCtx, q, limit)
}

// RefreshSearch implements RefreshSearch.
func (b *StoreBackend) RefreshSearch(ctx context.Context, rawQuery string) error {
	q := strings.TrimSpace(rawQuery)
	if q == "" {
		return nil
	}
	key := strings.ToLower(q)
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	prev, _ := b.cat.searches.Get(key)
	if fetcher == nil {
		b.cat.searches.Set(key, SearchView{Query: q, Status: "error", Error: "catalog search client not configured"})
		return nil
	}
	if prev.Status == "loading" && b.isStillLoading("search:"+key) {
		return nil
	}
	b.setLoadingNow("search:"+key, time.Now())
	b.cat.searches.Set(key, SearchView{Query: q, Status: "loading", UpdatedAt: prev.UpdatedAt, Result: prev.Result})

	b.goTracked(ctx, func(bgCtx context.Context) {
		defer b.clearLoadingNow("search:" + key)
		ctx, cancel := context.WithTimeout(WithMBMaxBusyRetries(httpclient.WithInteractivePriority(bgCtx), 1), remoteFetchTimeout)
		defer cancel()
		if _, hasKind, isBare := parseSearchMBIDQuery(q); hasKind || isBare {
			b.refreshSearchMBID(bgCtx, ctx, key, q, prev)
			return
		}
		res, err := fetcher.SearchCatalog(ctx, q)

		b.clearLoadingNow("search:" + key)
		if err != nil {
			log.Printf("WARN mb search %q failed: %v", q, err)
			errMsg := err.Error()
			if human := mb.HumanError(err); human != "" {
				errMsg = human
			}
			b.cat.searches.Set(key, SearchView{
				Query: q, Status: "error", UpdatedAt: prev.UpdatedAt, Error: errMsg, Result: prev.Result,
			})
			return
		}
		view := SearchView{
			Query:     q,
			Status:    "ready",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
			Result:    res,
		}
		b.cat.searches.Set(key, view)
		_ = stateSet(bgCtx, b, "mb_search:"+key, view)
	})
	return nil
}

func (b *StoreBackend) refreshSearchMBID(bgCtx, ctx context.Context, key, q string, prev SearchView) {
	view, ok, probeErr := b.resolveSearchMBIDRemote(ctx, q)
	b.clearLoadingNow("search:" + key)
	if ok {
		if view.Status == "ready" && view.Error == "" {
			_ = stateSet(bgCtx, b, "mb_search:"+key, view)
		}
		return
	}
	if probeErr != nil {
		errMsg := probeErr.Error()
		if human := mb.HumanError(probeErr); human != "" {
			errMsg = human
		}
		b.cat.searches.Set(key, SearchView{
			Query:     q,
			Status:    "error",
			UpdatedAt: prev.UpdatedAt,
			Error:     errMsg,
			Result:    prev.Result,
		})
		return
	}
	b.cat.searches.Set(key, SearchView{
		Query:  q,
		Status: "not_found",
		Error:  "MBID not found on MusicBrainz",
	})
}

// GetArtistDetail implements GetArtistDetail.
