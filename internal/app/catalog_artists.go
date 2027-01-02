package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// GetReleaseCalendar returns upcoming and recent release calendar entries.
func (b *StoreBackend) GetReleaseCalendar(ctx context.Context) ([]ReleaseCalendarItem, error) {
	return b.loadReleaseCalendar(ctx), nil
}

func (b *StoreBackend) loadReleaseCalendar(ctx context.Context) []ReleaseCalendarItem {
	if !b.st.HasDB() {
		return nil
	}
	rows, err := b.st.Artists().ListCalendarReleaseGroups(ctx, "")
	if err != nil {
		return nil
	}
	out := make([]ReleaseCalendarItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, ReleaseCalendarItem{
			ReleaseGroupMBID: r.ReleaseGroupMBID,
			Title:            r.Title,
			ArtistMBID:       r.ArtistMBID,
			ArtistName:       r.ArtistName,
			PrimaryType:      r.PrimaryType,
			FirstReleaseDate: r.FirstReleaseDate,
			Owned:            r.Owned,
		})
	}
	return out
}

// RecordingFetcher is an optional extension implemented by *mb.Client for direct recording MBID lookups.
type RecordingFetcher interface {
	GetRecording(ctx context.Context, recordingMBID string) (domain.TrackManifest, error)
}

// GetArtistDetail returns the artist profile, releases, and local tracks for an artist.
func (b *StoreBackend) GetArtistDetail(ctx context.Context, mbid string) (ArtistDetailView, error) {
	if st, ok := b.cat.artists.Get(mbid); ok {
		if st.Status == "loading" && !b.isStillLoading("artist:"+mbid) {
			st.Status = "error"
			if st.Error == "" {
				st.Error = "MusicBrainz artist fetch timed out; refresh to retry"
			}
		}
		return b.enrichArtistDetailFromDB(ctx, st), nil
	}

	var persisted ArtistDetailView
	if found, stale := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindArtist, mbid, artistEntityCacheTTL, &persisted); found && persisted.Status == "ready" {
		b.cat.artists.Set(mbid, persisted)
		if stale {
			_ = b.RefreshArtistDetail(ctx, mbid)
		}
		return b.enrichArtistDetailFromDB(ctx, persisted), nil
	}
	if ok, _ := b.getCachedStateJSON(ctx, "mb_artist_cache:"+mbid, artistEntityCacheTTL, &persisted); ok && persisted.Status == "ready" {
		b.cat.artists.Set(mbid, persisted)
		return b.enrichArtistDetailFromDB(ctx, persisted), nil
	}

	_ = b.RefreshArtistDetail(ctx, mbid)

	st, _ := b.cat.artists.Get(mbid)
	if st.Artist.MBID == "" {
		st.Artist.MBID = mbid
		st.Profile.MBID = mbid
	}
	return b.enrichArtistDetailFromDB(ctx, st), nil
}

func (b *StoreBackend) enrichArtistDetailFromDB(ctx context.Context, view ArtistDetailView) ArtistDetailView {
	mbid := view.Artist.MBID
	if mbid == "" {
		mbid = view.Profile.MBID
	}
	view.Artist.MBID = mbid
	view.Artist.Rule, view.Artist.RuleMode, view.Artist.RulePresetID, view.Artist.RulePresetName = b.resolveArtistRuleDetails(ctx, mbid)

	if b.st != nil && b.st.HasDB() {
		if a, ok, err := b.st.Artists().GetArtist(ctx, mbid); err == nil && ok {
			view.ArtistTracked = true
			view.Artist.Name = a.Name
			view.Artist.Monitored = a.Monitored
			if a.LastCheckedAt != nil {
				view.Artist.LastCheckedAt = a.LastCheckedAt.UTC().Format(time.RFC3339)
			}
		} else {
			view.ArtistTracked = false
			view.Artist.Monitored = false
		}
	} else {
		view.Artist.Monitored = false
	}
	if view.Artist.Name == "" {
		view.Artist.Name = view.Profile.Name
	}

	b.populateArtistLocalAlbumsOnly(ctx, &view)
	resolvedRGMap, trackRGMap := b.resolveArtistReleaseGroupMap(ctx, &view, view.LocalAlbums)

	allRGMBIDs := collectProfileRGMBIDs(view.Profile)
	ownedByRG := make(map[string]int)
	totalByRG := make(map[string]int)
	wantedStatusByRG := make(map[string]string)
	if b.st != nil && b.st.HasDB() {
		if len(allRGMBIDs) > 0 {
			if owned, total, err := b.st.Artists().ListRGOwnedAndTotalCountsForRGs(ctx, allRGMBIDs); err == nil {
				ownedByRG = owned
				totalByRG = total
			}
		}
		if ws, err := b.st.Wanted().ListWantedReleaseGroupStatuses(ctx); err == nil {
			wantedStatusByRG = ws
		}
	}

	localByRG, matchedLocal := matchLocalAlbumsToProfileRGs(view.LocalAlbums, view.Profile, resolvedRGMap)
	classify := func(groups []domain.ReleaseGroup) []DiscographyCard {
		return classifyArtistDiscographyCards(groups, ownedByRG, totalByRG, wantedStatusByRG, localByRG)
	}

	view.Albums = classify(view.Profile.Albums)
	view.SinglesEPs = classify(view.Profile.SinglesEPs)
	view.Compilations = classify(view.Profile.Compilations)
	view.LiveBootlegs = classify(view.Profile.LiveBootlegs)
	view.AppearsOn = classify(view.Profile.AppearsOn)
	view.RemoteArtistMBID = mbid
	view.UnmatchedLocalAlbums = filterUnmatchedLocalAlbums(view.LocalAlbums, matchedLocal)
	view.MismatchedAlbums = DetectArtistMismatchedAlbums(view.LocalAlbums, &view, resolvedRGMap, trackRGMap)

	view.PhotoURL = "/covers/artist?mbid=" + url.QueryEscape(mbid) + "&name=" + url.QueryEscape(view.Artist.Name)
	return view
}

func classifyArtistDiscographyCards(
	groups []domain.ReleaseGroup,
	ownedByRG, totalByRG map[string]int,
	wantedStatusByRG map[string]string,
	localByRG map[string]LibraryAlbumRow,
) []DiscographyCard {
	out := make([]DiscographyCard, 0, len(groups))
	for _, rg := range groups {
		locAlb, hasLocal := localByRG[domain.NormalizeMBID(rg.MBID)]
		owned := ownedByRG[rg.MBID]
		if hasLocal && owned == 0 {
			owned = locAlb.TrackCount
		}
		total := totalByRG[rg.MBID]
		cat := classifyLocalRGType(rg.PrimaryType, rg.SecondaryTypes, rg.Title, total)
		card := DiscographyCard{
			ReleaseGroup: rg,
			CoverURL:     "/covers/" + rg.MBID,
			StatusLabel:  discographyCardStatus(owned, total, wantedStatusByRG[rg.MBID]),
			OwnedTracks:  owned,
			TotalTracks:  total,
			TypeBadge:    ReleaseGroupTypeBadge(rg.PrimaryType, rg.SecondaryTypes, cat),
		}
		if hasLocal {
			card.ReleaseMBID = locAlb.ReleaseMBID
			card.FirstTrackID = locAlb.FirstTrackID
			card.Quality = locAlb.Quality
			card.ReadOnly = locAlb.ReadOnly
			card.LocalDetailURL = locAlb.DetailURL
			card.AlbumArtist = locAlb.AlbumArtist
			card.LocalTrackCount = locAlb.TrackCount
			if domain.IsValidMBID(locAlb.ReleaseMBID) {
				card.CoverURL = "/covers/" + locAlb.ReleaseMBID
			}
		}
		out = append(out, card)
	}
	return out
}

func discographyCardStatus(owned, total int, wantedStatus string) string {
	switch {
	case owned > 0 && total > 0 && owned < total:
		return fmt.Sprintf("Partial %d/%d", owned, total)
	case owned > 0:
		return "Owned"
	case wantedStatus == string(domain.WantedStatusDownloading) || wantedStatus == string(domain.WantedStatusSearching) || wantedStatus == string(domain.WantedStatusPending):
		return "Downloading"
	case wantedStatus == string(domain.WantedStatusFailed):
		return "Failed"
	default:
		return "Not Downloaded"
	}
}

func (b *StoreBackend) resolveLocalArtistIdentityWithTracks(ctx context.Context, name string, triggerRemote bool) (string, string, []LibraryTrackRow, map[string]string, bool) {
	canonName := name
	var resolvedMBID string

	if snap := b.peekLibrarySnapshot(); snap != nil && snap.artistIdentity != nil {
		canonName, resolvedMBID = resolveFromIdentityIndex(snap.artistIdentity, canonName)
	} else if b.st != nil && b.st.HasDB() {
		canonName, resolvedMBID = b.resolveArtistFromDB(ctx, canonName)
	}
	if resolvedMBID != "" || canonName == "" {
		return canonName, resolvedMBID, nil, nil, false
	}
	candidateTracks, releaseRGMap, err := b.loadArtistTracksAndRGMap(ctx, uniqueNonEmptyStrings(name, canonName))
	if promoted := canonicalArtistNameFromTracks(canonName, candidateTracks); promoted != "" {
		canonName = promoted
	}
	if trackMBID := b.resolveArtistMBIDFromLocalTracks(ctx, canonName, candidateTracks, triggerRemote); domain.IsValidMBID(trackMBID) {
		normMBID := domain.NormalizeMBID(trackMBID)
		if b.st != nil && b.st.HasDB() {
			if a, ok, aErr := b.st.Artists().GetArtist(ctx, normMBID); aErr == nil && ok && strings.TrimSpace(a.Name) != "" {
				canonName = strings.TrimSpace(a.Name)
			}
		}
		return canonName, normMBID, candidateTracks, releaseRGMap, err == nil
	}
	return canonName, "", candidateTracks, releaseRGMap, err == nil
}

func canonicalArtistNameFromTracks(queryName string, tracks []LibraryTrackRow) string {
	wantFold := domain.FoldSearchText(queryName)
	if wantFold == "" || len(tracks) == 0 {
		return queryName
	}
	counts := make(map[string]int)
	for _, tr := range tracks {
		aa := strings.TrimSpace(tr.AlbumArtist)
		ac := strings.TrimSpace(tr.ArtistCredit)
		switch {
		case aa != "" && domain.FoldSearchText(aa) == wantFold:
			counts[aa]++
		case ac != "" && domain.FoldSearchText(ac) == wantFold:
			counts[ac]++
		}
	}
	if len(counts) == 0 {
		return queryName
	}
	bestName := queryName
	bestCount := 0
	bestNonASCII := hasNonASCII(queryName)
	for spelling, cnt := range counts {
		nonASCII := hasNonASCII(spelling)
		if cnt > bestCount ||
			(cnt == bestCount && nonASCII && !bestNonASCII) ||
			(cnt == bestCount && nonASCII == bestNonASCII && spelling < bestName) {
			bestName = spelling
			bestCount = cnt
			bestNonASCII = nonASCII
		}
	}
	return bestName
}

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func resolveFromIdentityIndex(idx *matcher.ArtistIdentityIndex, name string) (string, string) {
	cn, mbid, ok := idx.Resolve(name)
	if !ok {
		return name, ""
	}
	if cn != "" {
		name = cn
	}
	if domain.IsValidMBID(mbid) {
		return name, domain.NormalizeMBID(mbid)
	}
	return name, ""
}

func (b *StoreBackend) resolveArtistFromDB(ctx context.Context, name string) (string, string) {
	dbArtists, err := b.st.Artists().ListArtists(ctx, "")
	if err != nil {
		return name, ""
	}
	idx := matcher.NewArtistIdentityIndex(nil)
	for _, a := range dbArtists {
		idx.Register(a.Name, a.MBID)
	}
	return resolveFromIdentityIndex(idx, name)
}

// GetLocalArtistDetail builds an Artist Profile view for a local-only artist (or switches
// to the remote MBZ artist profile when triggerRemote is true and an MBID is resolved).
func (b *StoreBackend) GetLocalArtistDetail(ctx context.Context, name string, triggerRemote bool) (ArtistDetailView, error) {
	name = strings.TrimSpace(name)
	canonName, resolvedMBID, preloadedTracks, preloadedRGMap, hasPreloaded := b.resolveLocalArtistIdentityWithTracks(ctx, name, triggerRemote)

	if triggerRemote && domain.IsValidMBID(resolvedMBID) {
		if view, err := b.GetArtistDetail(ctx, resolvedMBID); err == nil {
			if view.Artist.Name == "" {
				view.Artist.Name = canonName
			}
			view.ShowRemoteMB = true
			view.RemoteArtistMBID = resolvedMBID
			return view, nil
		}
	}

	photoURL := "/covers/artist?name=" + url.QueryEscape(canonName)
	if domain.IsValidMBID(resolvedMBID) {
		photoURL = "/covers/artist?mbid=" + url.QueryEscape(resolvedMBID) + "&name=" + url.QueryEscape(canonName)
	}
	view := ArtistDetailView{
		Artist:           ArtistRow{Name: canonName},
		Status:           "local",
		IsLocalOnly:      true,
		ShowRemoteMB:     false,
		RemoteArtistMBID: resolvedMBID,
		PhotoURL:         photoURL,
	}
	if triggerRemote && canonName != "" {
		view.ShowRemoteMB = true
		if matched, ok := b.tryResolveLocalArtistRemote(ctx, canonName, &view); ok {
			matched.ShowRemoteMB = true
			matched.RemoteArtistMBID = domain.FirstNonEmpty(matched.RemoteArtistMBID, matched.Artist.MBID)
			return matched, nil
		}
	}
	b.populateArtistLocalAlbumsWithTracks(ctx, &view, preloadedTracks, preloadedRGMap, hasPreloaded && view.Profile.Name == "" && len(view.Profile.Aliases) == 0 && (name == canonName || name == ""))
	return view, nil
}

func (b *StoreBackend) lookupCachedOrRemoteRelease(ctx context.Context, relMBID string, relEntities map[string]store.EntityCacheEntry, allowRemote bool) domain.Release {
	b.cat.mu.RLock()
	cMem, okMem := b.cat.relCache[relMBID]
	b.cat.mu.RUnlock()
	if okMem {
		return cMem.Release
	}
	var cached cachedReleaseMeta
	if ok, _ := b.getCachedStateJSON(ctx, "mb_release_cache:"+relMBID, releaseCacheTTL, &cached); ok {
		return cached.Release
	}
	if ent, ok := relEntities[relMBID]; ok && json.Unmarshal([]byte(ent.PayloadJSON), &cached) == nil {
		return cached.Release
	}
	if allowRemote && b.catalog != nil {
		rel, _ := b.catalog.GetRelease(ctx, relMBID)
		return rel
	}
	return domain.Release{}
}

func (b *StoreBackend) lookupCachedOrRemoteRGReleases(ctx context.Context, rgMBID string, rgEntities map[string]store.EntityCacheEntry, allowRemote bool) []domain.Release {
	var eds []domain.Release
	if ent, ok := rgEntities[rgMBID]; ok && json.Unmarshal([]byte(ent.PayloadJSON), &eds) == nil {
		return eds
	}
	if allowRemote && b.catalog != nil {
		eds, _ = b.catalog.GetReleaseGroupReleases(ctx, rgMBID)
	}
	return eds
}

func (b *StoreBackend) resolveArtistMBIDFromLocalTracks(ctx context.Context, name string, tracks []LibraryTrackRow, allowRemote bool) string {
	candidates := []string{name}
	var matching []LibraryTrackRow
	var relIDs, rgIDs []string
	seenRel := make(map[string]bool)
	seenRG := make(map[string]bool)
	for _, tr := range tracks {
		if !artistMatchesTrack(ctx, tr, candidates) {
			continue
		}
		matching = append(matching, tr)
		if relMBID := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(relMBID) && !seenRel[relMBID] {
			seenRel[relMBID] = true
			relIDs = append(relIDs, relMBID)
		}
		if rgMBID := domain.NormalizeMBID(tr.ReleaseGroupMBID); domain.IsValidMBID(rgMBID) && !seenRG[rgMBID] {
			seenRG[rgMBID] = true
			rgIDs = append(rgIDs, rgMBID)
		}
	}
	if len(matching) == 0 {
		return ""
	}
	if persisted := b.lookupPersistedArtistMBID(ctx, matching); persisted != "" {
		return persisted
	}
	var relEntities, rgEntities map[string]store.EntityCacheEntry
	if b.st != nil && b.st.HasDB() {
		if len(relIDs) > 0 {
			relEntities, _ = b.st.EntityCache().GetBatch(ctx, store.EntityCacheKindRelease, relIDs, releaseEntityCacheTTL)
		}
		if len(rgIDs) > 0 {
			rgEntities, _ = b.st.EntityCache().GetBatch(ctx, store.EntityCacheKindReleaseGroup, rgIDs, rgEntityCacheTTL)
		}
	}
	checkedRel := make(map[string]bool, len(relIDs))
	checkedRG := make(map[string]bool, len(rgIDs))
	for _, tr := range matching {
		if relMBID := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(relMBID) && !checkedRel[relMBID] {
			checkedRel[relMBID] = true
			rel := b.lookupCachedOrRemoteRelease(ctx, relMBID, relEntities, allowRemote)
			if aid := matchArtistMBIDOnRelease(rel, name); domain.IsValidMBID(aid) {
				return aid
			}
		}
		if rgMBID := domain.NormalizeMBID(tr.ReleaseGroupMBID); domain.IsValidMBID(rgMBID) && !checkedRG[rgMBID] {
			checkedRG[rgMBID] = true
			for _, ed := range b.lookupCachedOrRemoteRGReleases(ctx, rgMBID, rgEntities, allowRemote) {
				if aid := matchArtistMBIDOnRelease(ed, name); domain.IsValidMBID(aid) {
					return aid
				}
			}
		}
	}
	return ""
}

func (b *StoreBackend) lookupPersistedArtistMBID(ctx context.Context, matching []LibraryTrackRow) string {
	if b.st == nil || !b.st.HasDB() {
		return ""
	}
	paths := make([]string, 0, len(matching))
	for _, tr := range matching {
		if tr.Path != "" {
			paths = append(paths, tr.Path)
		}
	}
	if persisted, err := b.st.Tracks().GetArtistMBIDForTrackPaths(ctx, paths); err == nil && domain.IsValidMBID(persisted) {
		return persisted
	}
	return ""
}

// GetLocalArtistNameByTrackID resolves an artist name (and optional MBID) from a local track ID.
func (b *StoreBackend) GetLocalArtistNameByTrackID(ctx context.Context, trackID int64) (string, string) {
	if b.st == nil || !b.st.HasDB() || trackID <= 0 {
		return "", ""
	}
	tr, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil || !ok {
		return "", ""
	}
	name := domain.FirstNonEmpty(tr.AlbumArtist, tr.ArtistCredit)
	if mbid, mErr := b.st.Tracks().GetArtistMBIDForTrackPaths(ctx, []string{tr.Path}); mErr == nil && domain.IsValidMBID(mbid) {
		return name, mbid
	}
	return name, ""
}

// UnmatchLocalArtist clears persisted MusicBrainz artist MBIDs for tracks matching currentName.
func (b *StoreBackend) UnmatchLocalArtist(ctx context.Context, currentName string) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	currentName = strings.TrimSpace(currentName)
	if currentName == "" {
		return fmt.Errorf("artist name required")
	}
	matchedTracks, _, err := b.loadArtistTracksAndRGMap(ctx, []string{currentName})
	if err != nil {
		return err
	}
	candidates := []string{currentName}
	splitCache := make(map[string][]string)
	if err := b.st.InTx(ctx, "unmatch_local_artist tx", func(txSt *store.Store) error {
		for _, tr := range matchedTracks {
			if artistMatchesTrackCached(ctx, tr, candidates, splitCache) {
				if uErr := txSt.Tracks().UpsertTrackArtistMBIDs(ctx, tr.Path, "", ""); uErr != nil {
					return uErr
				}
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	}); err != nil {
		return err
	}
	b.recordAudit(ctx, "unmatch_local_artist", currentName, "cleared local artist MBID match")
	b.InvalidateCatalogCaches()
	return nil
}

// MatchLocalArtist links local tracks matching currentName to a MusicBrainz artist MBID.
func (b *StoreBackend) MatchLocalArtist(ctx context.Context, currentName, artistMBID, canonicalName string) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	mbid := domain.NormalizeMBID(artistMBID)
	if !domain.IsValidMBID(mbid) {
		return fmt.Errorf("valid MusicBrainz artist ID required")
	}
	currentName = strings.TrimSpace(currentName)
	canonicalName = strings.TrimSpace(canonicalName)
	if canonicalName == "" {
		canonicalName = currentName
	}
	if canonicalName == "" {
		return fmt.Errorf("artist name required")
	}
	matchedTracks, _, err := b.loadArtistTracksAndRGMap(ctx, []string{currentName})
	if err != nil {
		return err
	}
	candidates := []string{currentName}
	var matched []LibraryTrackRow
	splitCache := make(map[string][]string)
	for _, tr := range matchedTracks {
		if artistMatchesTrackCached(ctx, tr, candidates, splitCache) {
			matched = append(matched, tr)
		}
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	mbids := []string{mbid}
	var tagErrs []error
	for _, tr := range matched {
		if ro, _ := b.guard.IsReadOnlyPath(tr.Path); !ro && b.tagBackend != nil {
			patch := tagger.TagPatch{ArtistMBIDs: &mbids, AlbumArtistMBIDs: &mbids}
			if canonicalName != "" && matcher.ArtistNamesEquivalent(tr.AlbumArtist, currentName) {
				patch.AlbumArtist = &canonicalName
			}
			if _, err := tgr.ApplyTags(ctx, tr.Path, patch, tagger.ApplyOptions{}); err != nil {
				tagErrs = append(tagErrs, fmt.Errorf("apply tags %s: %w", tr.Path, err))
			}
		}
	}
	if len(tagErrs) > 0 {
		return errors.Join(tagErrs...)
	}
	b.notifyMutationWrite()
	if err := b.st.InTx(ctx, "match_local_artist tx", func(txSt *store.Store) error {
		if err := txSt.Artists().UpsertArtist(ctx, mbid, canonicalName, false); err != nil {
			return err
		}
		for _, tr := range matched {
			if err := txSt.Tracks().UpsertTrackAlbumArtist(ctx, tr.Path, canonicalName); err != nil {
				return err
			}
			if err := txSt.Tracks().UpsertTrackArtistMBIDs(ctx, tr.Path, mbid, mbid); err != nil {
				return err
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	}); err != nil {
		return err
	}
	b.recordAudit(ctx, "match_local_artist", canonicalName, fmt.Sprintf("matched %q to %s (%d tracks)", currentName, mbid, len(matched)))
	b.InvalidateCatalogCaches()
	return nil
}

// MergeArtists consolidates one or more source artist names onto a canonical target artist name/MBID.
func (b *StoreBackend) MergeArtists(ctx context.Context, sourceArtists []string, targetName, targetMBID string) (int, int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, 0, fmt.Errorf("database unavailable")
	}
	targetName = strings.TrimSpace(targetName)
	targetMBID = domain.NormalizeMBID(targetMBID)
	if targetName == "" {
		return 0, 0, fmt.Errorf("target artist name required")
	}
	var sources []string
	for _, s := range sourceArtists {
		if t := strings.TrimSpace(s); t != "" {
			sources = append(sources, t)
		}
	}
	if len(sources) == 0 {
		return 0, 0, fmt.Errorf("select at least one source artist")
	}
	matched, _, err := b.loadArtistTracksAndRGMap(ctx, sources)
	if err != nil {
		return 0, 0, err
	}
	skippedRO, err := b.applyMergeArtistTags(ctx, matched, targetName, targetMBID)
	if err != nil {
		return 0, skippedRO, err
	}
	b.notifyMutationWrite()
	if err := b.st.InTx(ctx, "merge_artists tx", func(txSt *store.Store) error {
		if domain.IsValidMBID(targetMBID) {
			if err := txSt.Artists().UpsertArtist(ctx, targetMBID, targetName, false); err != nil {
				return err
			}
		}
		for _, tr := range matched {
			if err := txSt.Tracks().UpsertTrackAlbumArtist(ctx, tr.Path, targetName); err != nil {
				return err
			}
			if domain.IsValidMBID(targetMBID) {
				if err := txSt.Tracks().UpsertTrackArtistMBIDs(ctx, tr.Path, targetMBID, targetMBID); err != nil {
					return err
				}
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	}); err != nil {
		return 0, skippedRO, err
	}
	b.recordAudit(ctx, "merge_artists", targetName, fmt.Sprintf("merged %d track(s) from %v (%d read-only DB-only)", len(matched), sources, skippedRO))
	b.InvalidateCatalogCaches()
	return len(matched), skippedRO, nil
}

func (b *StoreBackend) applyMergeArtistTags(ctx context.Context, matched []LibraryTrackRow, targetName, targetMBID string) (int, error) {
	tgr := tagger.New(b.guard, b.tagBackend)
	skippedRO := 0
	var tagErrs []error
	for _, tr := range matched {
		if ro, _ := b.guard.IsReadOnlyPath(tr.Path); ro {
			skippedRO++
			continue
		}
		if b.tagBackend == nil {
			continue
		}
		patch := tagger.TagPatch{AlbumArtist: &targetName}
		if domain.IsValidMBID(targetMBID) {
			mbids := []string{targetMBID}
			patch.AlbumArtistMBIDs = &mbids
			patch.ArtistMBIDs = &mbids
		}
		if _, err := tgr.ApplyTags(ctx, tr.Path, patch, tagger.ApplyOptions{}); err != nil {
			tagErrs = append(tagErrs, fmt.Errorf("apply tags %s: %w", tr.Path, err))
		}
	}
	return skippedRO, errors.Join(tagErrs...)
}

func matchArtistMBIDOnRelease(rel domain.Release, artistName string) string {
	wantExact := matcher.ArtistExactFoldKey(artistName)
	hasSymbols := strings.ContainsAny(artistName, "+!&/_")
	matchesName := func(candidate string) bool {
		if matcher.ArtistExactFoldKey(candidate) == wantExact {
			return true
		}
		return !hasSymbols && matcher.ArtistNamesEquivalent(candidate, artistName)
	}
	if len(rel.ArtistMBIDs) == 1 && domain.IsValidMBID(rel.ArtistMBIDs[0]) && matchesName(rel.ArtistCredit) {
		return domain.NormalizeMBID(rel.ArtistMBIDs[0])
	}
	for _, tr := range rel.Tracks {
		if len(tr.ArtistMBIDs) == 1 && domain.IsValidMBID(tr.ArtistMBIDs[0]) && matchesName(tr.ArtistCredit) {
			return domain.NormalizeMBID(tr.ArtistMBIDs[0])
		}
	}
	return ""
}

func (b *StoreBackend) tryResolveLocalArtistRemote(ctx context.Context, name string, view *ArtistDetailView) (ArtistDetailView, bool) {
	sv, err := b.GetSearch(ctx, name)
	if err != nil {
		return ArtistDetailView{}, false
	}
	wantExact := matcher.ArtistExactFoldKey(name)
	hasSymbols := strings.ContainsAny(name, "+!&/_")
	var candidates []mb.ArtistSearchHit
	for _, hit := range sv.Result.Artists {
		if !domain.IsValidMBID(hit.MBID) {
			continue
		}
		exactMatch := matcher.ArtistExactFoldKey(hit.Name) == wantExact
		equivMatch := !hasSymbols && matcher.ArtistNamesEquivalent(hit.Name, name)
		if exactMatch || equivMatch {
			candidates = append(candidates, hit)
		}
	}
	if detail, ok := b.resolveSingleOrOverlapArtist(ctx, name, candidates, view); ok {
		return detail, true
	}
	switch sv.Status {
	case "idle":
		_ = b.RefreshSearch(ctx, name)
	case "loading":
		// Keep local profile status clean; local-only artist view does not poll discography.
	default:
		if sv.Error != "" {
			view.Error = sv.Error
		}
	}
	return ArtistDetailView{}, false
}

func (b *StoreBackend) resolveSingleOrOverlapArtist(ctx context.Context, name string, candidates []mb.ArtistSearchHit, view *ArtistDetailView) (ArtistDetailView, bool) {
	if len(candidates) == 1 {
		detail, err := b.GetArtistDetail(ctx, candidates[0].MBID)
		if err != nil {
			return ArtistDetailView{}, false
		}
		if detail.Artist.Name == "" {
			detail.Artist.Name = name
		}
		detail.ShowRemoteMB = true
		return detail, true
	}
	if len(candidates) < 2 || view == nil || len(view.LocalAlbums) == 0 {
		return ArtistDetailView{}, false
	}
	localTitles := make(map[string]bool, len(view.LocalAlbums))
	for _, alb := range view.LocalAlbums {
		if k := matcher.NormalizeText(alb.Title); k != "" {
			localTitles[k] = true
		}
	}
	var bestDetail ArtistDetailView
	bestOverlap, runnerUp := 0, 0
	for _, hit := range candidates {
		detail, err := b.GetArtistDetail(ctx, hit.MBID)
		if err != nil {
			continue
		}
		overlap := countArtistAlbumOverlap(detail, localTitles)
		if overlap > bestOverlap {
			runnerUp = bestOverlap
			bestOverlap = overlap
			bestDetail = detail
		} else if overlap > runnerUp {
			runnerUp = overlap
		}
	}
	if bestOverlap == 0 || bestOverlap <= runnerUp {
		return ArtistDetailView{}, false
	}
	if bestDetail.Artist.Name == "" {
		bestDetail.Artist.Name = name
	}
	bestDetail.ShowRemoteMB = true
	return bestDetail, true
}

func countArtistAlbumOverlap(detail ArtistDetailView, localTitles map[string]bool) int {
	overlap := 0
	for _, cards := range [][]DiscographyCard{detail.Albums, detail.SinglesEPs, detail.Compilations, detail.LiveBootlegs} {
		for _, card := range cards {
			if localTitles[matcher.NormalizeText(card.ReleaseGroup.Title)] {
				overlap++
			}
		}
	}
	return overlap
}

func uniqueNonEmptyStrings(vals ...string) []string {
	seen := make(map[string]bool, len(vals))
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func collectProfileRGMBIDs(prof mb.ArtistProfile) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(groups []domain.ReleaseGroup) {
		for _, rg := range groups {
			id := domain.NormalizeMBID(rg.MBID)
			if domain.IsValidMBID(id) && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	add(prof.Albums)
	add(prof.SinglesEPs)
	add(prof.Compilations)
	add(prof.LiveBootlegs)
	add(prof.AppearsOn)
	return out
}

func (b *StoreBackend) loadArtistTracksAndRGMap(ctx context.Context, names []string) ([]LibraryTrackRow, map[string]string, error) {
	candidates := uniqueNonEmptyStrings(names...)
	if len(candidates) == 0 {
		return nil, nil, nil
	}
	var tracks []LibraryTrackRow
	var releaseRGMap map[string]string
	if snap := b.peekLibrarySnapshot(); snap != nil {
		tracks = snap.lookupArtistTracks(candidates...)
		releaseRGMap = snap.releaseRGMap
	} else if b.st != nil && b.st.HasDB() {
		qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
		defer cancel()
		dbRows, err := b.st.Tracks().ListTracksByArtistNames(qCtx, candidates)
		if err != nil {
			return nil, nil, err
		}
		b.mu.RLock()
		defRule := b.defaultRule
		b.mu.RUnlock()
		tracks = mapStoreTracksToWeb(ctx, dbRows, QualityProfileForRule(defRule))
		releaseRGMap, _ = b.st.Artists().ListReleaseToRGMap(qCtx)
	}
	splitCache := make(map[string][]string, len(tracks)/4+8)
	matched := make([]LibraryTrackRow, 0, len(tracks))
	for _, tr := range tracks {
		if artistMatchesTrackCached(ctx, tr, candidates, splitCache) {
			matched = append(matched, tr)
		}
	}
	return matched, releaseRGMap, nil
}

func (b *StoreBackend) populateArtistLocalAlbumsOnly(ctx context.Context, view *ArtistDetailView) {
	b.populateArtistLocalAlbumsWithTracks(ctx, view, nil, nil, false)
}

func (b *StoreBackend) populateArtistLocalAlbumsWithTracks(ctx context.Context, view *ArtistDetailView, tracks []LibraryTrackRow, releaseRGMap map[string]string, preloaded bool) {
	if view == nil {
		return
	}
	names := make([]string, 0, 2+len(view.Profile.Aliases))
	names = append(names, view.Artist.Name, view.Profile.Name)
	names = append(names, view.Profile.Aliases...)
	candidates := uniqueNonEmptyStrings(names...)
	if len(candidates) == 0 {
		return
	}
	if !preloaded {
		var err error
		tracks, releaseRGMap, err = b.loadArtistTracksAndRGMap(ctx, candidates)
		if err != nil {
			return
		}
	}
	agg := NewLibraryAggregator()
	view.TrackCount = 0
	view.TotalSizeBytes = 0
	for _, tr := range tracks {
		view.TrackCount++
		view.TotalSizeBytes += tr.SizeBytes
		ak := ComputeLibraryAlbumKey(tr, false, releaseRGMap)
		agg.addAlbumTrack(tr, ak, nil)
	}
	albums, _, _ := agg.BuildSorted(LibraryQuery{Sort: "year", Dir: "desc"})
	view.LocalAlbums = albums
	b.classifyLocalArtistDiscography(ctx, view, candidates)
}

func (b *StoreBackend) classifyLocalArtistDiscography(ctx context.Context, view *ArtistDetailView, candidates []string) {
	if view == nil || len(view.LocalAlbums) == 0 {
		return
	}
	rgTypes := make(map[string]store.ReleaseGroupRow)
	if b.st != nil && b.st.HasDB() {
		var rgIDs []string
		seen := make(map[string]bool)
		for _, alb := range view.LocalAlbums {
			rg := domain.NormalizeMBID(alb.ReleaseGroupMBID)
			if domain.IsValidMBID(rg) && !seen[rg] {
				seen[rg] = true
				rgIDs = append(rgIDs, rg)
			}
		}
		if rows, err := b.st.Artists().ListReleaseGroupsByMBIDs(ctx, rgIDs); err == nil {
			for _, row := range rows {
				rgTypes[domain.NormalizeMBID(row.MBID)] = row
			}
		}
	}
	for _, alb := range view.LocalAlbums {
		rg := domain.NormalizeMBID(alb.ReleaseGroupMBID)
		row, hasRG := rgTypes[rg]
		if matcher.IsVariousArtists(alb.AlbumArtist) || !artistMatchesCandidates(alb.AlbumArtist, candidates) {
			if hasRG {
				alb.TypeBadge = ReleaseGroupTypeBadge(row.PrimaryType, row.SecondaryTypes, classifyLocalRGType(row.PrimaryType, row.SecondaryTypes, alb.Title, alb.TrackCount))
			}
			view.LocalAppearsOn = append(view.LocalAppearsOn, alb)
			continue
		}
		var primary string
		var secondary []string
		if hasRG {
			primary = row.PrimaryType
			secondary = row.SecondaryTypes
		}
		cat := classifyLocalRGType(primary, secondary, alb.Title, alb.TrackCount)
		alb.TypeBadge = ReleaseGroupTypeBadge(primary, secondary, cat)
		switch cat {
		case "ep":
			view.LocalEPs = append(view.LocalEPs, alb)
		case "single":
			view.LocalSingles = append(view.LocalSingles, alb)
		case "compilation":
			view.LocalCompilations = append(view.LocalCompilations, alb)
		case "live":
			view.LocalLive = append(view.LocalLive, alb)
		case "remix":
			view.LocalRemixes = append(view.LocalRemixes, alb)
		case "soundtrack":
			view.LocalSoundtracks = append(view.LocalSoundtracks, alb)
		case "appears_on":
			view.LocalAppearsOn = append(view.LocalAppearsOn, alb)
		default:
			view.LocalAlbumsMain = append(view.LocalAlbumsMain, alb)
		}
	}
}

func artistMatchesCandidates(albumArtist string, candidates []string) bool {
	if strings.TrimSpace(albumArtist) == "" {
		return true
	}
	for _, c := range candidates {
		if matcher.ArtistNamesEquivalent(albumArtist, c) {
			return true
		}
	}
	return false
}

// ClassifyRGCategory maps primary/secondary release-group types into the unified
// discography taxonomy: album, ep, single, compilation, live, remix, soundtrack, appears_on.
func ClassifyRGCategory(primary string, secondary []string) string {
	for _, s := range secondary {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "live", "bootleg":
			return "live"
		case "soundtrack":
			return "soundtrack"
		case "remix":
			return "remix"
		case "compilation":
			return "compilation"
		case "spokenword", "demo", "dj-mix", "interview", "audio drama", "audiobook", "mixtape/street":
			return "appears_on"
		}
	}
	switch strings.ToLower(strings.TrimSpace(primary)) {
	case "ep":
		return "ep"
	case "single":
		return "single"
	case "album", "":
		return "album"
	default:
		return "appears_on"
	}
}

// ReleaseGroupTypeBadge returns the specific display badge label for a release group.
func ReleaseGroupTypeBadge(primary string, secondary []string, category string) string {
	for _, s := range secondary {
		trimmed := strings.TrimSpace(s)
		switch strings.ToLower(trimmed) {
		case "live":
			return "Live"
		case "soundtrack":
			return "Soundtrack"
		case "remix":
			return "Remix"
		case "compilation":
			return "Compilation"
		case "spokenword", "demo", "dj-mix", "interview", "audio drama", "audiobook", "mixtape/street", "bootleg":
			return trimmed
		}
	}
	switch category {
	case "live":
		return "Live"
	case "soundtrack":
		return "Soundtrack"
	case "remix":
		return "Remix"
	case "compilation":
		return "Compilation"
	case "ep":
		return "EP"
	case "single":
		return "Single"
	case "appears_on":
		if p := strings.TrimSpace(primary); p != "" && !strings.EqualFold(p, "album") {
			return p
		}
		return "Appears On"
	default:
		if p := strings.TrimSpace(primary); p != "" {
			return p
		}
		return "Album"
	}
}

func classifyLocalRGType(primary string, secondary []string, title string, trackCount int) string {
	if len(secondary) > 0 || strings.TrimSpace(primary) != "" {
		return ClassifyRGCategory(primary, secondary)
	}
	low := " " + strings.ToLower(strings.TrimSpace(title)) + " "
	if strings.Contains(low, " soundtrack ") || strings.Contains(low, " ost ") || strings.Contains(low, "(ost)") || strings.Contains(low, "[ost]") {
		return "soundtrack"
	}
	if strings.Contains(low, " remix") || strings.Contains(low, "(remix)") || strings.Contains(low, "[remix]") {
		return "remix"
	}
	if strings.Contains(low, " live at ") || strings.Contains(low, " live in ") || strings.Contains(low, "(live)") || strings.Contains(low, "[live]") {
		return "live"
	}
	if strings.Contains(low, " greatest hits ") || strings.Contains(low, " best of ") || strings.Contains(low, " anthology ") || strings.Contains(low, " compilation ") {
		return "compilation"
	}
	if strings.Contains(low, " ep ") || strings.HasSuffix(low, " ep ") || strings.Contains(low, "(ep)") || strings.Contains(low, "[ep]") {
		return "ep"
	}
	if strings.Contains(low, " single ") || strings.Contains(low, "(single)") || (trackCount > 0 && trackCount <= 2) {
		return "single"
	}
	return "album"
}

func (b *StoreBackend) loadDBReleaseRGMapForIDs(ctx context.Context, relIDs []string) map[string]string {
	out := make(map[string]string)
	if b.st == nil || !b.st.HasDB() || len(relIDs) == 0 {
		return out
	}
	rows, err := b.st.Artists().ListReleasesByMBIDs(ctx, relIDs)
	if err != nil {
		return out
	}
	for _, row := range rows {
		r := domain.NormalizeMBID(row.MBID)
		rg := domain.NormalizeMBID(row.ReleaseGroupMBID)
		if domain.IsValidMBID(r) && domain.IsValidMBID(rg) && rg != r {
			out[r] = rg
		}
	}
	return out
}

func buildProfileRGsByTitle(view *ArtistDetailView) map[string][]domain.ReleaseGroup {
	rgsByTitle := make(map[string][]domain.ReleaseGroup)
	if view == nil {
		return rgsByTitle
	}
	addTitle := func(groups []domain.ReleaseGroup) {
		for _, rg := range groups {
			if nt := matcher.NormalizeText(rg.Title); nt != "" {
				rgsByTitle[nt] = append(rgsByTitle[nt], rg)
			}
		}
	}
	addTitle(view.Profile.Albums)
	addTitle(view.Profile.SinglesEPs)
	addTitle(view.Profile.Compilations)
	addTitle(view.Profile.LiveBootlegs)
	addTitle(view.Profile.AppearsOn)
	return rgsByTitle
}

func (b *StoreBackend) lookupReleaseRGInCaches(ctx context.Context, relID, albumTitle string, rgsByTitle map[string][]domain.ReleaseGroup, relEntities, rgEntities map[string]store.EntityCacheEntry) string {
	b.cat.mu.RLock()
	cachedMem, okMem := b.cat.relCache[relID]
	b.cat.mu.RUnlock()
	if okMem {
		if rg := domain.NormalizeMBID(cachedMem.Release.ReleaseGroupMBID); domain.IsValidMBID(rg) && rg != relID {
			return rg
		}
	}
	if b.st == nil || !b.st.HasDB() {
		return ""
	}
	var cached cachedReleaseMeta
	if ok, _ := b.getCachedStateJSON(ctx, "mb_release_cache:"+relID, releaseCacheTTL, &cached); ok {
		if rg := domain.NormalizeMBID(cached.Release.ReleaseGroupMBID); domain.IsValidMBID(rg) && rg != relID {
			return rg
		}
	} else if ent, ok := relEntities[relID]; ok && json.Unmarshal([]byte(ent.PayloadJSON), &cached) == nil {
		if rg := domain.NormalizeMBID(cached.Release.ReleaseGroupMBID); domain.IsValidMBID(rg) && rg != relID {
			return rg
		}
	}
	for _, candidateRG := range rgsByTitle[matcher.NormalizeText(albumTitle)] {
		var eds []domain.Release
		if ent, ok := rgEntities[domain.NormalizeMBID(candidateRG.MBID)]; ok && json.Unmarshal([]byte(ent.PayloadJSON), &eds) == nil {
			for _, ed := range eds {
				if domain.NormalizeMBID(ed.MBID) == relID {
					return domain.NormalizeMBID(candidateRG.MBID)
				}
			}
		}
	}
	return ""
}

func (b *StoreBackend) batchLoadAlbumEntityCaches(ctx context.Context, albums []LibraryAlbumRow, resolvedRGMap map[string]string, rgsByTitle map[string][]domain.ReleaseGroup) (relEntities, rgEntities map[string]store.EntityCacheEntry) {
	if b.st == nil || !b.st.HasDB() {
		return nil, nil
	}
	var unresolvedRelIDs, candidateRGIDs []string
	seenRG := make(map[string]bool)
	for i := range albums {
		relID := domain.NormalizeMBID(albums[i].ReleaseMBID)
		if relID == "" || resolvedRGMap[relID] != "" {
			continue
		}
		unresolvedRelIDs = append(unresolvedRelIDs, relID)
		for _, rg := range rgsByTitle[matcher.NormalizeText(albums[i].Title)] {
			rgID := domain.NormalizeMBID(rg.MBID)
			if rgID != "" && !seenRG[rgID] {
				seenRG[rgID] = true
				candidateRGIDs = append(candidateRGIDs, rgID)
			}
		}
	}
	if len(unresolvedRelIDs) > 0 {
		relEntities, _ = b.st.EntityCache().GetBatch(ctx, store.EntityCacheKindRelease, unresolvedRelIDs, releaseEntityCacheTTL)
	}
	if len(candidateRGIDs) > 0 {
		rgEntities, _ = b.st.EntityCache().GetBatch(ctx, store.EntityCacheKindReleaseGroup, candidateRGIDs, rgEntityCacheTTL)
	}
	return relEntities, rgEntities
}

func (b *StoreBackend) resolveArtistReleaseGroupMap(ctx context.Context, view *ArtistDetailView, albums []LibraryAlbumRow) (map[string]string, map[string]string) {
	relIDs := make([]string, 0, len(albums))
	for i := range albums {
		if relID := domain.NormalizeMBID(albums[i].ReleaseMBID); relID != "" {
			relIDs = append(relIDs, relID)
		}
	}
	resolvedRGMap := b.loadDBReleaseRGMapForIDs(ctx, relIDs)
	trackRGMap := make(map[string]string)
	rgsByTitle := buildProfileRGsByTitle(view)
	relEntities, rgEntities := b.batchLoadAlbumEntityCaches(ctx, albums, resolvedRGMap, rgsByTitle)

	bgSyncQueued := 0
	for i := range albums {
		alb := &albums[i]
		relID := domain.NormalizeMBID(alb.ReleaseMBID)
		if relID == "" {
			continue
		}
		if rgID := domain.NormalizeMBID(alb.ReleaseGroupMBID); domain.IsValidMBID(rgID) && rgID != relID {
			if resolvedRGMap[relID] == "" {
				resolvedRGMap[relID] = rgID
			}
			trackRGMap[relID] = rgID
		}
		if resolvedRGMap[relID] == "" {
			if rg := b.lookupReleaseRGInCaches(ctx, relID, alb.Title, rgsByTitle, relEntities, rgEntities); rg != "" {
				resolvedRGMap[relID] = rg
			}
		}
		if resolvedRGMap[relID] == "" {
			if bgSyncQueued < 6 && b.catalog != nil {
				b.triggerReleaseSyncAsync(ctx, relID)
				bgSyncQueued++
			}
			continue
		}
		alb.ReleaseGroupMBID = resolvedRGMap[relID]
		alb.RemoteDetailURL = canonicalAlbumURL(alb.ReleaseGroupMBID, relID, 0)
	}
	return resolvedRGMap, trackRGMap
}

func indexProfileRGs(prof mb.ArtistProfile) (map[string]domain.ReleaseGroup, map[string]domain.ReleaseGroup) {
	profileRGs := make(map[string]domain.ReleaseGroup)
	rgByTitle := make(map[string]domain.ReleaseGroup)
	add := func(groups []domain.ReleaseGroup) {
		for _, rg := range groups {
			id := domain.NormalizeMBID(rg.MBID)
			if !domain.IsValidMBID(id) {
				continue
			}
			profileRGs[id] = rg
			if nt := matcher.NormalizeText(rg.Title); nt != "" {
				if _, exists := rgByTitle[nt]; !exists {
					rgByTitle[nt] = rg
				}
			}
		}
	}
	add(prof.Albums)
	add(prof.SinglesEPs)
	add(prof.Compilations)
	add(prof.LiveBootlegs)
	add(prof.AppearsOn)
	return profileRGs, rgByTitle
}

func localAlbumMatchKey(alb LibraryAlbumRow) string {
	if alb.DetailURL != "" {
		return alb.DetailURL
	}
	return fmt.Sprintf("%s|%s|%d", alb.ReleaseMBID, alb.Title, alb.FirstTrackID)
}

func matchLocalAlbumsToProfileRGs(albums []LibraryAlbumRow, prof mb.ArtistProfile, resolvedRGMap map[string]string) (map[string]LibraryAlbumRow, map[string]bool) {
	profileRGs, rgByTitle := indexProfileRGs(prof)
	localByRG := make(map[string]LibraryAlbumRow)
	matchedLocal := make(map[string]bool)

	for _, alb := range albums {
		relID := domain.NormalizeMBID(alb.ReleaseMBID)
		rgID := resolvedAlbumRG(alb, resolvedRGMap, nil)
		matchedRG := ""
		if rgID != "" {
			if _, ok := profileRGs[rgID]; ok {
				matchedRG = rgID
			}
		} else if relID != "" {
			// Fallback: when a tagged release stub lacks hydrated release->RG metadata, match normalized title within the same artist's discography.
			if candRG, titleHit := rgByTitle[matcher.NormalizeText(alb.Title)]; titleHit {
				matchedRG = domain.NormalizeMBID(candRG.MBID)
			}
		}
		if matchedRG == "" {
			continue
		}
		matchedLocal[localAlbumMatchKey(alb)] = true
		if existing, exists := localByRG[matchedRG]; !exists || alb.TrackCount > existing.TrackCount {
			localByRG[matchedRG] = alb
		}
	}
	return localByRG, matchedLocal
}

func filterUnmatchedLocalAlbums(albums []LibraryAlbumRow, matchedLocal map[string]bool) []LibraryAlbumRow {
	var out []LibraryAlbumRow
	for _, alb := range albums {
		if !matchedLocal[localAlbumMatchKey(alb)] {
			out = append(out, alb)
		}
	}
	return out
}

func resolvedAlbumRG(alb LibraryAlbumRow, releaseRGMap, trackRGMap map[string]string) string {
	relMBID := domain.NormalizeMBID(alb.ReleaseMBID)
	if relMBID != "" && releaseRGMap != nil {
		if cand := domain.NormalizeMBID(releaseRGMap[relMBID]); cand != "" && cand != relMBID {
			return cand
		}
	}
	if relMBID != "" && trackRGMap != nil {
		if cand := domain.NormalizeMBID(trackRGMap[relMBID]); cand != "" && cand != relMBID {
			return cand
		}
	}
	if cand := domain.NormalizeMBID(alb.ReleaseGroupMBID); cand != "" && (relMBID == "" || cand != relMBID) {
		return cand
	}
	return ""
}

func artistMatchesTrack(ctx context.Context, tr LibraryTrackRow, candidateNames []string) bool {
	return artistMatchesTrackCached(ctx, tr, candidateNames, nil)
}

func artistMatchesTrackCached(ctx context.Context, tr LibraryTrackRow, candidateNames []string, splitCache map[string][]string) bool {
	for _, name := range candidateNames {
		if matcher.ArtistNamesEquivalent(tr.AlbumArtist, name) || matcher.ArtistNamesEquivalent(tr.ArtistCredit, name) {
			return true
		}
	}
	splitField := func(raw string) []string {
		if splitCache != nil {
			if cached, ok := splitCache[raw]; ok {
				return cached
			}
		}
		parts := matcher.SplitCreditedArtists(ctx, raw, nil, nil, nil)
		if splitCache != nil {
			splitCache[raw] = parts
		}
		return parts
	}
	splitAA := splitField(tr.AlbumArtist)
	splitAC := splitField(tr.ArtistCredit)
	for _, name := range candidateNames {
		for _, part := range splitAA {
			if matcher.ArtistNamesEquivalent(part, name) {
				return true
			}
		}
		for _, part := range splitAC {
			if matcher.ArtistNamesEquivalent(part, name) {
				return true
			}
		}
	}
	return false
}

// DetectArtistMismatchedAlbums finds local albums whose verified release group differs from the artist profile.
func DetectArtistMismatchedAlbums(albums []LibraryAlbumRow, view *ArtistDetailView, releaseRGMap, trackRGMap map[string]string) []ArtistMismatchedAlbum {
	expectedRGs := make(map[string]domain.ReleaseGroup)
	rgByTitle := make(map[string]domain.ReleaseGroup)
	registerSection := func(cards []DiscographyCard) {
		for _, c := range cards {
			id := domain.NormalizeMBID(c.ReleaseGroup.MBID)
			if id == "" {
				continue
			}
			expectedRGs[id] = c.ReleaseGroup
			if nt := matcher.NormalizeText(c.ReleaseGroup.Title); nt != "" {
				if _, exists := rgByTitle[nt]; !exists {
					rgByTitle[nt] = c.ReleaseGroup
				}
			}
		}
	}
	registerSection(view.Albums)
	registerSection(view.SinglesEPs)
	registerSection(view.Compilations)
	registerSection(view.LiveBootlegs)
	registerSection(view.AppearsOn)
	if len(expectedRGs) == 0 {
		return nil
	}

	var out []ArtistMismatchedAlbum
	seen := make(map[string]bool)
	dedupKey := func(alb LibraryAlbumRow, actualRG string) string {
		normTitle := matcher.NormalizeText(alb.Title)
		group := domain.NormalizeMBID(alb.ReleaseMBID)
		if group == "" {
			group = actualRG
		}
		if group == "" {
			group = domain.NormalizeMBID(alb.ReleaseGroupMBID)
		}
		return normTitle + "\x00" + group
	}
	for _, alb := range albums {
		relMBID := domain.NormalizeMBID(alb.ReleaseMBID)
		actualRG := resolvedAlbumRG(alb, releaseRGMap, trackRGMap)
		if actualRG != "" {
			if _, ok := expectedRGs[actualRG]; !ok {
				key := dedupKey(alb, actualRG)
				if seen[key] {
					continue
				}
				seen[key] = true
				expHint := ""
				if expRG, titleHit := rgByTitle[matcher.NormalizeText(alb.Title)]; titleHit {
					expHint = fmt.Sprintf("%s (%s)", expRG.Title, expRG.MBID)
				}
				out = append(out, ArtistMismatchedAlbum{
					Album:      alb,
					ActualRG:   actualRG,
					ExpectedRG: expHint,
					Reason:     "Filed under a different MusicBrainz release group (" + actualRG + ")",
				})
			}
			continue
		}
		if relMBID == "" {
			if expRG, titleHit := rgByTitle[matcher.NormalizeText(alb.Title)]; titleHit {
				key := dedupKey(alb, "")
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, ArtistMismatchedAlbum{
					Album:      alb,
					ExpectedRG: fmt.Sprintf("%s (%s)", expRG.Title, expRG.MBID),
					Reason:     "Unmatched local album matches remote release group " + expRG.Title,
				})
			}
		}
	}
	return out
}

// ArtistAutoMatchSummary reports the result of auto-matching an artist's mismatched albums.
type ArtistAutoMatchSummary struct {
	Matched int `json:"matched"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
}

func extractMBIDFromHint(hint string) string {
	idx := strings.LastIndex(hint, "(")
	end := strings.LastIndex(hint, ")")
	if idx >= 0 && end > idx+1 {
		if norm := domain.NormalizeMBID(hint[idx+1 : end]); domain.IsValidMBID(norm) {
			return norm
		}
	}
	if norm := domain.NormalizeMBID(hint); domain.IsValidMBID(norm) {
		return norm
	}
	return ""
}

// AutoMatchArtistMismatchedAlbums matches writable mismatched local albums against
// their expected release group from the artist's MusicBrainz discography.
func (b *StoreBackend) AutoMatchArtistMismatchedAlbums(ctx context.Context, artistMBID string) (ArtistAutoMatchSummary, error) {
	normArtist := domain.NormalizeMBID(artistMBID)
	if !domain.IsValidMBID(normArtist) {
		return ArtistAutoMatchSummary{}, fmt.Errorf("invalid artist MBID")
	}
	ctx = WithMBMaxBusyRetries(httpclient.WithInteractivePriority(ctx), 1)
	detail, err := b.GetArtistDetail(ctx, normArtist)
	if err != nil {
		return ArtistAutoMatchSummary{}, err
	}
	var sum ArtistAutoMatchSummary
	if len(detail.MismatchedAlbums) == 0 {
		return sum, nil
	}

	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()

	rgByTitle := make(map[string]domain.ReleaseGroup)
	register := func(cards []DiscographyCard) {
		for _, c := range cards {
			id := domain.NormalizeMBID(c.ReleaseGroup.MBID)
			if !domain.IsValidMBID(id) {
				continue
			}
			if nt := matcher.NormalizeText(c.ReleaseGroup.Title); nt != "" {
				if _, exists := rgByTitle[nt]; !exists {
					rgByTitle[nt] = c.ReleaseGroup
				}
			}
		}
	}
	register(detail.Albums)
	register(detail.SinglesEPs)
	register(detail.Compilations)
	register(detail.LiveBootlegs)
	register(detail.AppearsOn)

	for _, item := range detail.MismatchedAlbums {
		if item.Album.ReadOnly {
			sum.Skipped++
			continue
		}
		targetRG := extractMBIDFromHint(item.ExpectedRG)
		if targetRG == "" {
			if rg, ok := rgByTitle[matcher.NormalizeText(item.Album.Title)]; ok {
				targetRG = domain.NormalizeMBID(rg.MBID)
			}
		}
		if !domain.IsValidMBID(targetRG) {
			sum.Skipped++
			continue
		}
		bestReleaseMBID, ok := b.pickBestEditionForAlbum(ctx, fetcher, item.Album, targetRG)
		if !ok || strings.EqualFold(bestReleaseMBID, domain.NormalizeMBID(item.Album.ReleaseMBID)) {
			sum.Skipped++
			continue
		}
		ref := domain.AlbumRef{
			ReleaseMBID: item.Album.ReleaseMBID,
			TrackID:     item.Album.FirstTrackID,
		}
		paths, pErr := b.albumRefPaths(ctx, ref)
		if pErr != nil || len(paths) == 0 {
			sum.Failed++
			continue
		}
		if mErr := b.matchAlbumPathsToRelease(ctx, paths, bestReleaseMBID); mErr != nil {
			sum.Failed++
			continue
		}
		sum.Matched++
	}
	return sum, nil
}

func (b *StoreBackend) pickBestEditionForAlbum(ctx context.Context, fetcher CatalogFetcher, alb LibraryAlbumRow, rgMBID string) (string, bool) {
	editions, _ := b.loadReleaseGroupEditions(ctx, rgMBID)
	if len(editions) == 0 && fetcher != nil {
		if fetched, err := fetcher.GetReleaseGroupReleases(ctx, rgMBID); err == nil && len(fetched) > 0 {
			editions = fetched
		}
	}
	if len(editions) == 0 {
		return "", false
	}
	ref := domain.AlbumRef{
		ReleaseMBID: alb.ReleaseMBID,
		TrackID:     alb.FirstTrackID,
	}
	paths, err := b.albumRefPaths(ctx, ref)
	if err != nil || len(paths) == 0 {
		return "", false
	}
	rows, err := b.st.Tracks().ListTracksByPaths(ctx, paths)
	if err != nil || len(rows) == 0 {
		return "", false
	}
	tracks := make([]TrackRow, 0, len(rows))
	for _, r := range rows {
		tracks = append(tracks, TrackRow{
			ID:          r.ID,
			Path:        r.Path,
			Title:       r.TrackTitle,
			DiscNumber:  r.DiscNumber,
			TrackNumber: r.TrackNumber,
			DurationMS:  r.DurationMS,
			Owned:       true,
		})
	}
	var best domain.Release
	bestScore := 0
	for _, ed := range editions {
		if sc := ScoreReleaseTracklistMatch(tracks, ed); sc > bestScore {
			bestScore = sc
			best = ed
		}
	}
	if bestScore < 40 || !domain.IsValidMBID(best.MBID) {
		return "", false
	}
	return domain.NormalizeMBID(best.MBID), true
}

// RefreshArtistDetail implements RefreshArtistDetail.
func (b *StoreBackend) RefreshArtistDetail(ctx context.Context, mbid string) error {
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	prev, _ := b.cat.artists.Get(mbid)
	if fetcher == nil {
		b.cat.artists.Set(mbid, ArtistDetailView{
			Artist: ArtistRow{MBID: mbid}, Status: "error", Error: "catalog client not configured",
		})
		return nil
	}
	if prev.Status == "loading" && b.isStillLoading("artist:"+mbid) {
		return nil
	}
	b.setLoadingNow("artist:"+mbid, time.Now())
	b.cat.artists.Set(mbid, ArtistDetailView{
		Artist: ArtistRow{MBID: mbid, Name: prev.Artist.Name}, Profile: prev.Profile, Status: "loading", UpdatedAt: prev.UpdatedAt,
	})

	b.goTracked(ctx, func(bgCtx context.Context) {
		defer b.clearLoadingNow("artist:" + mbid)
		ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), remoteFetchTimeout)
		defer cancel()
		prof, err := fetcher.GetArtistProfile(ctx, mbid)
		if err != nil {
			stale := prev
			if stale.Profile.Name == "" && len(stale.Profile.Albums) == 0 && b.st != nil && b.st.HasDB() {
				var cached ArtistDetailView
				if ok, _ := store.GetEntityCacheJSON(bgCtx, b.st, store.EntityCacheKindArtist, mbid, 0, &cached); ok && (cached.Profile.Name != "" || len(cached.Profile.Albums) > 0) {
					stale = cached
				}
			}
			b.clearLoadingNow("artist:" + mbid)
			if stale.Profile.Name != "" || len(stale.Profile.Albums) > 0 {
				b.cat.artists.Set(mbid, ArtistDetailView{
					Artist:    ArtistRow{MBID: mbid, Name: domain.FirstNonEmpty(stale.Artist.Name, stale.Profile.Name)},
					Profile:   stale.Profile,
					Status:    "ready",
					Error:     "Showing cached profile (MusicBrainz unavailable: " + err.Error() + ")",
					UpdatedAt: stale.UpdatedAt,
				})
				return
			}
			b.cat.artists.Set(mbid, ArtistDetailView{
				Artist: ArtistRow{MBID: mbid, Name: prev.Artist.Name}, Profile: prev.Profile, Status: "error", Error: err.Error(), UpdatedAt: prev.UpdatedAt,
			})
			return
		}
		view := ArtistDetailView{
			Artist:    ArtistRow{MBID: mbid, Name: prof.Name},
			Profile:   prof,
			Status:    "ready",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		b.clearLoadingNow("artist:" + mbid)
		b.cat.artists.Set(mbid, view)

		_ = stateSet(bgCtx, b, "mb_artist_cache:"+mbid, view)
		_ = store.PutEntityCacheJSON(bgCtx, b.st, store.EntityCacheKindArtist, mbid, view)
		b.maybePruneEntityCache(bgCtx)
	})
	return nil
}
