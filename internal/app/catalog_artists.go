package app

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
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
	b.mu.RLock()
	if cached, ok := b.artistCache.Get(mbid); ok {
		b.mu.RUnlock()
		return b.enrichArtistDetailFromDB(ctx, cached), nil
	}
	if st, ok := b.artistState[mbid]; ok {
		b.mu.RUnlock()
		return b.enrichArtistDetailFromDB(ctx, st), nil
	}
	b.mu.RUnlock()

	var persisted ArtistDetailView
	if found, stale := store.GetEntityCacheJSON(ctx, b.st, "artist", mbid, artistEntityCacheTTL, &persisted); found && persisted.Status == "ready" {
		b.mu.Lock()
		b.artistCache.Set(mbid, persisted)
		b.artistState[mbid] = persisted
		b.mu.Unlock()
		if stale {
			_ = b.RefreshArtistDetail(ctx, mbid)
		}
		return b.enrichArtistDetailFromDB(ctx, persisted), nil
	}
	if ok, _ := b.getCachedStateJSON(ctx, "mb_artist_cache:"+mbid, artistEntityCacheTTL, &persisted); ok && persisted.Status == "ready" {
		b.mu.Lock()
		b.artistCache.Set(mbid, persisted)
		b.artistState[mbid] = persisted
		b.mu.Unlock()
		return b.enrichArtistDetailFromDB(ctx, persisted), nil
	}

	_ = b.RefreshArtistDetail(ctx, mbid)

	b.mu.RLock()
	st := b.artistState[mbid]
	b.mu.RUnlock()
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
	view.Artist.Rule = b.getArtistRule(ctx, mbid)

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

	ownedByRG := make(map[string]int)
	totalByRG := make(map[string]int)
	wantedStatusByRG := make(map[string]string)
	if b.st != nil && b.st.HasDB() {
		if owned, total, err := b.st.Artists().ListRGOwnedAndTotalCounts(ctx); err == nil {
			ownedByRG = owned
			totalByRG = total
		}
		if ws, err := b.st.Wanted().ListWantedReleaseGroupStatuses(ctx); err == nil {
			wantedStatusByRG = ws
		}
	}

	classifyCards := func(groups []domain.ReleaseGroup) []DiscographyCard {
		out := make([]DiscographyCard, 0, len(groups))
		for _, rg := range groups {
			owned := ownedByRG[rg.MBID]
			total := totalByRG[rg.MBID]
			label := "Missing"
			if owned > 0 && total > 0 && owned >= total {
				label = "Owned"
			} else if owned > 0 && total > 0 {
				label = fmt.Sprintf("Partial %d/%d", owned, total)
			} else if owned > 0 {
				label = "Owned"
			} else if ws := wantedStatusByRG[rg.MBID]; ws == "downloading" || ws == "searching" || ws == "pending" {
				label = "Downloading"
			} else if ws == "failed" {
				label = "Failed"
			}
			out = append(out, DiscographyCard{
				ReleaseGroup: rg,
				CoverURL:     "/covers/" + rg.MBID,
				StatusLabel:  label,
				OwnedTracks:  owned,
				TotalTracks:  total,
			})
		}
		return out
	}

	view.Albums = classifyCards(view.Profile.Albums)
	view.SinglesEPs = classifyCards(view.Profile.SinglesEPs)
	view.Compilations = classifyCards(view.Profile.Compilations)
	view.LiveBootlegs = classifyCards(view.Profile.LiveBootlegs)
	view.AppearsOn = classifyCards(view.Profile.AppearsOn)

	view.PhotoURL = "/covers/artist?mbid=" + url.QueryEscape(mbid) + "&name=" + url.QueryEscape(view.Artist.Name)
	b.populateArtistLocalAlbumsAndMismatches(ctx, &view)
	return view
}

// GetLocalArtistDetail builds an Artist Profile view for a local-only artist (or redirects
// transparently to an existing MBID profile when matched via identity aliases).
func (b *StoreBackend) GetLocalArtistDetail(ctx context.Context, name string, triggerRemote bool) (ArtistDetailView, error) {
	name = strings.TrimSpace(name)
	allTracks, _ := b.loadAllLibraryTracks(ctx)
	identityIdx, _ := b.buildLibraryArtistIndexAndRGMap(ctx, allTracks, false)
	if canonName, mbid, ok := identityIdx.Resolve(name); ok {
		if canonName != "" {
			name = canonName
		}
		if domain.IsValidMBID(mbid) {
			view, err := b.GetArtistDetail(ctx, mbid)
			view.ShowRemoteMB = true
			return view, err
		}
	}

	if trackArtistMBID := b.resolveArtistMBIDFromLocalTracks(ctx, name, allTracks, triggerRemote); domain.IsValidMBID(trackArtistMBID) {
		view, err := b.GetArtistDetail(ctx, trackArtistMBID)
		if err == nil {
			if view.Artist.Name == "" {
				view.Artist.Name = name
			}
			view.ShowRemoteMB = triggerRemote
			return view, nil
		}
	}
	if !triggerRemote {
		b.triggerUncachedArtistReleaseSyncAsync(name, allTracks)
	}

	view := ArtistDetailView{
		Artist:       ArtistRow{Name: name},
		Status:       "local",
		IsLocalOnly:  true,
		ShowRemoteMB: triggerRemote,
		PhotoURL:     "/covers/artist?name=" + url.QueryEscape(name),
	}
	if triggerRemote && name != "" {
		if matched, ok := b.tryResolveLocalArtistRemote(ctx, name, &view); ok {
			return matched, nil
		}
	}
	b.populateArtistLocalAlbumsAndMismatches(ctx, &view)
	return view, nil
}

func (b *StoreBackend) resolveArtistMBIDFromLocalTracks(ctx context.Context, name string, tracks []LibraryTrackRow, allowRemote bool) string {
	seenRel := make(map[string]bool)
	seenRG := make(map[string]bool)
	candidates := []string{name}
	for _, tr := range tracks {
		if !artistMatchesTrack(tr, candidates) {
			continue
		}
		if relMBID := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(relMBID) && !seenRel[relMBID] {
			seenRel[relMBID] = true
			var cached cachedReleaseMeta
			var rel domain.Release
			if ok, _ := b.getCachedStateJSON(ctx, "mb_release_cache:"+relMBID, releaseCacheTTL, &cached); ok {
				rel = cached.Release
			} else if found, _ := store.GetEntityCacheJSON(ctx, b.st, "release", relMBID, releaseEntityCacheTTL, &cached); found {
				rel = cached.Release
			} else if allowRemote && b.catalog != nil {
				rel, _ = b.catalog.GetRelease(ctx, relMBID)
			}
			if aid := matchArtistMBIDOnRelease(rel, name); domain.IsValidMBID(aid) {
				return aid
			}
		}
		if rgMBID := domain.NormalizeMBID(tr.ReleaseGroupMBID); domain.IsValidMBID(rgMBID) && !seenRG[rgMBID] {
			seenRG[rgMBID] = true
			var eds []domain.Release
			if found, _ := store.GetEntityCacheJSON(ctx, b.st, "release_group", rgMBID, rgEntityCacheTTL, &eds); !found && allowRemote && b.catalog != nil {
				eds, _ = b.catalog.GetReleaseGroupReleases(ctx, rgMBID)
			}
			for _, ed := range eds {
				if aid := matchArtistMBIDOnRelease(ed, name); domain.IsValidMBID(aid) {
					return aid
				}
			}
		}
	}
	return ""
}

func (b *StoreBackend) triggerUncachedArtistReleaseSyncAsync(name string, tracks []LibraryTrackRow) {
	if b.catalog == nil {
		return
	}
	candidates := []string{name}
	var uncached []string
	seen := make(map[string]bool)
	for _, tr := range tracks {
		if !artistMatchesTrack(tr, candidates) {
			continue
		}
		relMBID := domain.NormalizeMBID(tr.ReleaseMBID)
		if !domain.IsValidMBID(relMBID) || seen[relMBID] {
			continue
		}
		seen[relMBID] = true
		var cached cachedReleaseMeta
		if ok, _ := b.getCachedStateJSON(context.Background(), "mb_release_cache:"+relMBID, releaseCacheTTL, &cached); ok {
			continue
		}
		if found, _ := store.GetEntityCacheJSON(context.Background(), b.st, "release", relMBID, releaseEntityCacheTTL, &cached); found {
			continue
		}
		uncached = append(uncached, relMBID)
		if len(uncached) >= 3 {
			break
		}
	}
	for _, relMBID := range uncached {
		b.triggerReleaseSyncAsync(relMBID)
	}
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
	allTracks, err := b.loadAllLibraryTracks(ctx)
	if err != nil {
		return err
	}
	candidates := []string{currentName}
	var matched []LibraryTrackRow
	for _, tr := range allTracks {
		if artistMatchesTrack(tr, candidates) {
			matched = append(matched, tr)
		}
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	mbids := []string{mbid}
	for _, tr := range matched {
		if ro, _ := b.guard.IsReadOnlyPath(tr.Path); !ro && b.tagBackend != nil {
			patch := tagger.TagPatch{ArtistMBIDs: &mbids, AlbumArtistMBIDs: &mbids}
			if canonicalName != "" && matcher.ArtistNamesEquivalent(tr.AlbumArtist, currentName) {
				patch.AlbumArtist = &canonicalName
			}
			_, _ = tgr.ApplyTags(ctx, tr.Path, patch, tagger.ApplyOptions{})
		}
	}
	if err := b.st.InTx(ctx, "match_local_artist tx", func(txSt *store.Store) error {
		if err := txSt.Artists().UpsertArtist(ctx, mbid, canonicalName, false); err != nil {
			return err
		}
		for _, tr := range matched {
			if err := txSt.Tracks().UpsertTrackAlbumArtist(ctx, tr.Path, canonicalName); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	_, _ = b.audit.Record(ctx, "match_local_artist", canonicalName, fmt.Sprintf("matched %q to %s (%d tracks)", currentName, mbid, len(matched)), "", nil)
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
	allTracks, err := b.loadAllLibraryTracks(ctx)
	if err != nil {
		return 0, 0, err
	}
	var matched []LibraryTrackRow
	for _, tr := range allTracks {
		if artistMatchesTrack(tr, sources) {
			matched = append(matched, tr)
		}
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	skippedRO := 0
	for _, tr := range matched {
		if ro, _ := b.guard.IsReadOnlyPath(tr.Path); ro {
			skippedRO++
			continue
		}
		if b.tagBackend != nil {
			patch := tagger.TagPatch{AlbumArtist: &targetName}
			if domain.IsValidMBID(targetMBID) {
				mbids := []string{targetMBID}
				patch.AlbumArtistMBIDs = &mbids
				patch.ArtistMBIDs = &mbids
			}
			_, _ = tgr.ApplyTags(ctx, tr.Path, patch, tagger.ApplyOptions{})
		}
	}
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
		}
		return nil
	}); err != nil {
		return 0, skippedRO, err
	}
	_, _ = b.audit.Record(ctx, "merge_artists", targetName, fmt.Sprintf("merged %d track(s) from %v (%d read-only DB-only)", len(matched), sources, skippedRO), "", nil)
	b.InvalidateCatalogCaches()
	return len(matched), skippedRO, nil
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
	for _, hit := range sv.Result.Artists {
		if !domain.IsValidMBID(hit.MBID) {
			continue
		}
		exactMatch := matcher.ArtistExactFoldKey(hit.Name) == wantExact
		equivMatch := !hasSymbols && matcher.ArtistNamesEquivalent(hit.Name, name)
		if !exactMatch && !equivMatch {
			continue
		}
		if detail, dErr := b.GetArtistDetail(ctx, hit.MBID); dErr == nil {
			if detail.Artist.Name == "" {
				detail.Artist.Name = name
			}
			detail.ShowRemoteMB = true
			return detail, true
		}
	}
	switch sv.Status {
	case "idle":
		_ = b.RefreshSearch(ctx, name)
		view.Status = "loading"
	case "loading":
		view.Status = "loading"
	default:
		if sv.Error != "" {
			view.Error = sv.Error
		}
	}
	return ArtistDetailView{}, false
}

func (b *StoreBackend) populateArtistLocalAlbumsAndMismatches(ctx context.Context, view *ArtistDetailView) {
	if view == nil {
		return
	}
	names := make([]string, 0, 1+len(view.Profile.Aliases))
	if n := strings.TrimSpace(domain.FirstNonEmpty(view.Artist.Name, view.Profile.Name)); n != "" {
		names = append(names, n)
	}
	names = append(names, view.Profile.Aliases...)
	if len(names) == 0 {
		return
	}

	allTracks, err := b.loadAllLibraryTracks(ctx)
	if err != nil {
		return
	}
	var releaseRGMap map[string]string
	if b.st != nil && b.st.HasDB() {
		releaseRGMap, _ = b.st.Artists().ListReleaseToRGMap(ctx)
	}

	agg := NewLibraryAggregator()
	trackRGMap := make(map[string]string)
	for _, tr := range allTracks {
		if !artistMatchesTrack(tr, names) {
			continue
		}
		view.TrackCount++
		ak := ComputeLibraryAlbumKey(tr, false, releaseRGMap)
		agg.addAlbumTrack(tr, ak, nil)
		if tr.ReleaseMBID != "" && releaseRGMap != nil {
			if rg := releaseRGMap[domain.NormalizeMBID(tr.ReleaseMBID)]; rg != "" {
				trackRGMap[ak] = rg
			}
		}
	}
	albums, _, _ := agg.BuildSorted(LibraryQuery{Sort: "year", Dir: "desc"})
	view.LocalAlbums = albums
	view.MismatchedAlbums = DetectArtistMismatchedAlbums(albums, view, releaseRGMap, trackRGMap)
}

func artistMatchesTrack(tr LibraryTrackRow, candidateNames []string) bool {
	for _, name := range candidateNames {
		if matcher.ArtistNamesEquivalent(tr.AlbumArtist, name) || matcher.ArtistNamesEquivalent(tr.ArtistCredit, name) {
			return true
		}
	}
	splitAA := matcher.SplitCreditedArtists(context.Background(), tr.AlbumArtist, nil, nil, nil)
	splitAC := matcher.SplitCreditedArtists(context.Background(), tr.ArtistCredit, nil, nil, nil)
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

// DetectArtistMismatchedAlbums finds local albums whose release group differs from the artist profile.
func DetectArtistMismatchedAlbums(albums []LibraryAlbumRow, view *ArtistDetailView, releaseRGMap, trackRGMap map[string]string) []ArtistMismatchedAlbum {
	expectedRGs := make(map[string]domain.ReleaseGroup)
	rgByTitle := make(map[string]domain.ReleaseGroup)
	registerSection := func(cards []DiscographyCard) {
		for _, c := range cards {
			expectedRGs[c.ReleaseGroup.MBID] = c.ReleaseGroup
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
	_ = trackRGMap

	var out []ArtistMismatchedAlbum
	for _, alb := range albums {
		relMBID := domain.NormalizeMBID(alb.ReleaseMBID)
		actualRG := ""
		if relMBID != "" && releaseRGMap != nil {
			actualRG = releaseRGMap[relMBID]
		}
		if actualRG != "" {
			if _, ok := expectedRGs[actualRG]; !ok {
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
				continue
			}
		}
		if relMBID == "" {
			if expRG, titleHit := rgByTitle[matcher.NormalizeText(alb.Title)]; titleHit {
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

// RefreshArtistDetail implements RefreshArtistDetail.
func (b *StoreBackend) RefreshArtistDetail(_ context.Context, mbid string) error {
	b.mu.Lock()
	fetcher := b.catalog
	prev, hasPrev := b.artistCache.Get(mbid)
	if !hasPrev {
		prev = b.artistState[mbid]
	}
	if fetcher == nil {
		b.artistState[mbid] = ArtistDetailView{
			Artist: ArtistRow{MBID: mbid}, Status: "error", Error: "catalog client not configured",
		}
		b.mu.Unlock()
		return nil
	}
	if prev.Status == "loading" && b.isStillLoading("artist:"+mbid) {
		b.mu.Unlock()
		return nil
	}
	b.setLoadingNow("artist:"+mbid, time.Now())
	b.artistState[mbid] = ArtistDetailView{
		Artist: ArtistRow{MBID: mbid, Name: prev.Artist.Name}, Profile: prev.Profile, Status: "loading", UpdatedAt: prev.UpdatedAt,
	}
	b.mu.Unlock()

	b.goTracked(func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), remoteFetchTimeout)
		defer cancel()
		prof, err := fetcher.GetArtistProfile(ctx, mbid)

		b.mu.Lock()
		defer b.mu.Unlock()
		if err != nil {
			b.artistState[mbid] = ArtistDetailView{
				Artist: ArtistRow{MBID: mbid, Name: prev.Artist.Name}, Profile: prev.Profile, Status: "error", Error: err.Error(), UpdatedAt: prev.UpdatedAt,
			}
			return
		}
		view := ArtistDetailView{
			Artist:    ArtistRow{MBID: mbid, Name: prof.Name},
			Profile:   prof,
			Status:    "ready",
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		}
		b.artistCache.Set(mbid, view)
		b.artistState[mbid] = view
		pruneStateMap(b.artistState, remoteCacheCapacity, mbid)
		_ = b.setStateJSON(context.Background(), "mb_artist_cache:"+mbid, view)
		_ = store.PutEntityCacheJSON(context.Background(), b.st, "artist", mbid, view)
		b.maybePruneEntityCache(context.Background())
	})
	return nil
}
