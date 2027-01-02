package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func isTransientMBStaleFallbackErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mb.ErrUpstreamPaused) {
		return true
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusServiceUnavailable || apiErr.StatusCode == http.StatusTooManyRequests
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		return se.StatusCode == http.StatusServiceUnavailable || se.StatusCode == http.StatusTooManyRequests
	}
	return false
}

const (
	artistReleaseGroupsCacheTTL = 7 * 24 * time.Hour
	releaseGroupCacheTTL        = 7 * 24 * time.Hour
	releaseCacheTTL             = 30 * 24 * time.Hour
)

type cachedArtistRGs struct {
	MBID          string                `json:"mbid"`
	ReleaseGroups []domain.ReleaseGroup `json:"release_groups"`
}

type cachedReleasePayload struct {
	Release   domain.Release   `json:"release"`
	Editions  []domain.Release `json:"editions,omitempty"`
	CheckedAt time.Time        `json:"checked_at"`
}

func (w *Worker) cachedListArtistReleaseGroups(ctx context.Context, artistMBID string, maxAge time.Duration) ([]domain.ReleaseGroup, error) {
	norm := domain.NormalizeMBID(artistMBID)
	var cached cachedArtistRGs
	found, stale := store.GetEntityCacheJSON(ctx, w.st, store.EntityCacheKindArtistRGs, norm, maxAge, &cached)
	hasUsable := found && len(cached.ReleaseGroups) > 0
	if hasUsable && !stale {
		mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "artist_rgs/" + norm, Outcome: "cache_hit"})
		return cached.ReleaseGroups, nil
	}
	if w.mb == nil {
		if hasUsable {
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "artist_rgs/" + norm, Outcome: "stale_fallback"})
			return cached.ReleaseGroups, nil
		}
		return nil, nil
	}
	rgs, err := w.mb.ListArtistReleaseGroups(ctx, norm)
	if err != nil {
		if hasUsable && isTransientMBStaleFallbackErr(err) {
			domain.Debugf("mb_cache: fallback to stale artist release groups mbid=%s err=%v", norm, err)
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "artist_rgs/" + norm, Outcome: "stale_fallback", Error: err.Error()})
			return cached.ReleaseGroups, nil
		}
		return nil, err
	}
	if w.st != nil && w.st.HasDB() && len(rgs) > 0 {
		_ = store.PutEntityCacheJSON(ctx, w.st, store.EntityCacheKindArtistRGs, norm, cachedArtistRGs{
			MBID:          norm,
			ReleaseGroups: rgs,
		})
	}
	return rgs, nil
}

func (w *Worker) cachedGetReleaseGroupReleases(ctx context.Context, lister ReleaseGroupLister, rgMBID string, maxAge time.Duration) ([]domain.Release, error) {
	norm := domain.NormalizeMBID(rgMBID)
	var cached []domain.Release
	found, stale := store.GetEntityCacheJSON(ctx, w.st, store.EntityCacheKindReleaseGroup, norm, maxAge, &cached)
	hasUsable := found && len(cached) > 0
	if hasUsable && !stale {
		mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release_group/" + norm, Outcome: "cache_hit"})
		return cached, nil
	}
	if lister == nil {
		if hasUsable {
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release_group/" + norm, Outcome: "stale_fallback"})
			return cached, nil
		}
		return nil, nil
	}
	rels, err := lister.GetReleaseGroupReleases(ctx, norm)
	if err != nil {
		if hasUsable && isTransientMBStaleFallbackErr(err) {
			domain.Debugf("mb_cache: fallback to stale release_group mbid=%s err=%v", norm, err)
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release_group/" + norm, Outcome: "stale_fallback", Error: err.Error()})
			return cached, nil
		}
		return nil, err
	}
	if w.st != nil && w.st.HasDB() && len(rels) > 0 {
		_ = store.PutEntityCacheJSON(ctx, w.st, store.EntityCacheKindReleaseGroup, norm, rels)
	}
	return rels, nil
}

type cachedISRCLookup struct {
	Hits     []mb.RecordingSearchHit `json:"hits,omitempty"`
	NotFound bool                    `json:"not_found,omitempty"`
}

func (w *Worker) cachedLookupISRC(ctx context.Context, lookup ISRCLookup, normISRC string, maxAge time.Duration) ([]mb.RecordingSearchHit, error) {
	if lookup == nil || normISRC == "" {
		return nil, nil
	}
	var cached cachedISRCLookup
	found, stale := store.GetEntityCacheJSON(ctx, w.st, store.EntityCacheKindISRC, normISRC, maxAge, &cached)
	if found && !stale {
		mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "isrc/" + normISRC, Outcome: "cache_hit"})
		return cached.Hits, nil
	}
	hits, err := lookup.LookupISRC(ctx, normISRC)
	if err != nil {
		var apiErr *mb.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			if w.st != nil && w.st.HasDB() {
				_ = store.PutEntityCacheJSON(ctx, w.st, store.EntityCacheKindISRC, normISRC, cachedISRCLookup{NotFound: true})
			}
			return nil, nil
		}
		if found && isTransientMBStaleFallbackErr(err) {
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "isrc/" + normISRC, Outcome: "stale_fallback", Error: err.Error()})
			return cached.Hits, nil
		}
		return nil, err
	}
	if w.st != nil && w.st.HasDB() {
		_ = store.PutEntityCacheJSON(ctx, w.st, store.EntityCacheKindISRC, normISRC, cachedISRCLookup{Hits: hits})
	}
	return hits, nil
}

func (w *Worker) cachedResolveBestRelease(ctx context.Context, rgMBID string, maxAge time.Duration) (domain.Release, error) {
	norm := domain.NormalizeMBID(rgMBID)
	if w.mb == nil || !domain.IsValidMBID(norm) {
		return domain.Release{}, nil
	}
	lister, ok := w.mb.(ReleaseGroupLister)
	if !ok || lister == nil {
		return w.mb.ResolveBestRelease(ctx, norm)
	}
	candidates, err := w.cachedGetReleaseGroupReleases(ctx, lister, norm, maxAge)
	if err != nil {
		return domain.Release{}, err
	}
	if len(candidates) == 0 {
		return w.mb.ResolveBestRelease(ctx, norm)
	}
	best, ok := mb.SelectBestRelease(candidates)
	if !ok {
		return domain.Release{}, fmt.Errorf("no releases found for release group %s", norm)
	}
	return w.cachedGetRelease(ctx, best.MBID, releaseCacheTTL)
}

func (w *Worker) cachedGetRelease(ctx context.Context, releaseMBID string, maxAge time.Duration) (domain.Release, error) {
	norm := domain.NormalizeMBID(releaseMBID)
	var cached cachedReleasePayload
	found, stale := store.GetEntityCacheJSON(ctx, w.st, store.EntityCacheKindRelease, norm, maxAge, &cached)
	hasUsable := found && cached.Release.MBID != "" && len(cached.Release.Tracks) > 0
	if hasUsable && !stale {
		mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release/" + norm, Outcome: "cache_hit"})
		return cached.Release, nil
	}
	if w.mb == nil {
		if hasUsable {
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release/" + norm, Outcome: "stale_fallback"})
			return cached.Release, nil
		}
		return domain.Release{}, nil
	}
	rel, err := w.mb.GetRelease(ctx, norm)
	if err != nil {
		if hasUsable && isTransientMBStaleFallbackErr(err) {
			domain.Debugf("mb_cache: fallback to stale release mbid=%s err=%v", norm, err)
			mb.RecordRequestLog(mb.RequestLogEntry{Method: "CACHE", Path: "release/" + norm, Outcome: "stale_fallback", Error: err.Error()})
			return cached.Release, nil
		}
		return domain.Release{}, err
	}
	if w.st != nil && w.st.HasDB() && rel.MBID != "" && len(rel.Tracks) > 0 {
		_ = store.PutEntityCacheJSON(ctx, w.st, store.EntityCacheKindRelease, norm, cachedReleasePayload{
			Release:   rel,
			Editions:  cached.Editions,
			CheckedAt: time.Now().UTC(),
		})
	}
	return rel, nil
}
