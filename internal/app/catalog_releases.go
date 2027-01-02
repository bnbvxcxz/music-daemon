package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

const (
	artistEntityCacheTTL  = 7 * 24 * time.Hour
	rgEntityCacheTTL      = 7 * 24 * time.Hour
	releaseEntityCacheTTL = 30 * 24 * time.Hour
)

// GetReleaseCalendar returns the monitored release calendar entries.
func (b *StoreBackend) maybePruneEntityCache(ctx context.Context) {
	if b.st == nil || !b.st.HasDB() {
		return
	}
	b.cat.mu.Lock()
	if b.cat.relSyncChecked == nil {
		b.cat.relSyncChecked = make(map[string]time.Time)
	}
	last := b.cat.relSyncChecked["entity_cache_prune"]
	if time.Since(last) < time.Hour {
		b.cat.mu.Unlock()
		return
	}
	b.cat.relSyncChecked["entity_cache_prune"] = time.Now()
	b.cat.mu.Unlock()

	_, _ = b.st.EntityCache().Prune(ctx, map[store.EntityCacheKind]time.Duration{
		store.EntityCacheKindArtist:       artistEntityCacheTTL,
		store.EntityCacheKindArtistRGs:    artistEntityCacheTTL,
		store.EntityCacheKindReleaseGroup: rgEntityCacheTTL,
		store.EntityCacheKindRelease:      releaseEntityCacheTTL,
	}, artistEntityCacheTTL)
}

// GetReleaseGroupDetail renders a canonical album view for release_group_mbid with
// Aurral-style pressing/edition selection (preferring explicit ?release= -> owned pressing -> canonical official).
func (b *StoreBackend) GetReleaseGroupDetail(ctx context.Context, rgMBID, selectedReleaseMBID string) (ReleaseDetailView, error) {
	rgMBID = domain.NormalizeMBID(rgMBID)
	selectedReleaseMBID = domain.NormalizeMBID(selectedReleaseMBID)

	editions, stale := b.loadReleaseGroupEditions(ctx, rgMBID)
	inLib := b.loadOwnedReleaseMBIDSet(ctx)
	primaryMBID := b.GetPrimaryReleaseGroupEdition(ctx, rgMBID)
	chosenMBID := selectReleaseGroupEdition(selectedReleaseMBID, primaryMBID, editions, inLib)

	var rgSyncing bool
	if len(editions) == 0 || stale {
		rgSyncing = b.triggerReleaseGroupSyncAsync(ctx, rgMBID)
		if chosenMBID == "" {
			return b.buildEmptyReleaseGroupView(ctx, rgMBID, editions, inLib, rgSyncing), nil
		}
	}

	detail, err := b.GetReleaseDetail(ctx, chosenMBID)
	if err != nil {
		return ReleaseDetailView{}, err
	}
	if rgSyncing {
		detail.Syncing = true
	}
	detail.IsReleaseGroupView = true
	detail.ReleaseGroupMBID = rgMBID
	detail.PrimaryEditionMBID = primaryMBID
	if detail.Release.ReleaseGroupMBID == "" {
		detail.Release.ReleaseGroupMBID = rgMBID
	}
	detail.RemoteReleaseGroupMBID = rgMBID
	detail.RemoteReleaseMBID = chosenMBID
	detail.RemoteURL = canonicalAlbumURL(rgMBID, chosenMBID, 0)
	if len(editions) > 0 {
		detail.Editions = editions
	}
	if len(detail.InLibraryEditions) == 0 && len(inLib) > 0 {
		detail.InLibraryEditions = inLib
	}
	return detail, nil
}

func (b *StoreBackend) loadReleaseGroupEditions(ctx context.Context, rgMBID string) ([]domain.Release, bool) {
	var editions []domain.Release
	var stale bool
	if found, s := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindReleaseGroup, rgMBID, rgEntityCacheTTL, &editions); found && len(editions) > 0 {
		stale = s
	} else {
		_, _ = b.getStateJSON(ctx, "mb_rg_editions:"+rgMBID, &editions)
	}
	if len(editions) > 0 {
		if editionsNeedMetadataRefresh(editions) {
			stale = true
		}
		return editions, stale
	}
	if b.st == nil || !b.st.HasDB() {
		return editions, stale
	}
	dbRels, err := b.st.Artists().ListEditionsByReleaseGroup(ctx, rgMBID)
	if err != nil {
		return editions, stale
	}
	for _, rr := range dbRels {
		editions = append(editions, domain.Release{
			MBID:             domain.NormalizeMBID(rr.MBID),
			ReleaseGroupMBID: rgMBID,
			Title:            rr.Title,
			ArtistCredit:     rr.ArtistCredit,
			Country:          rr.Country,
			Status:           rr.Status,
			Format:           rr.Format,
			ReleaseDate:      rr.ReleaseDate,
			CatalogNumber:    rr.CatalogNumber,
			Label:            rr.Label,
			TrackCount:       rr.TrackCount,
		})
	}
	if len(editions) > 0 && editionsNeedMetadataRefresh(editions) {
		stale = true
	}
	return editions, stale
}

func editionsNeedMetadataRefresh(editions []domain.Release) bool {
	for _, ed := range editions {
		if strings.TrimSpace(ed.ReleaseDate) == "" &&
			strings.TrimSpace(ed.Country) == "" &&
			strings.TrimSpace(ed.Format) == "" &&
			ed.TrackCount == 0 &&
			len(ed.Tracks) == 0 {
			return true
		}
	}
	return false
}

func (b *StoreBackend) loadOwnedReleaseMBIDSet(ctx context.Context) map[string]bool {
	inLib := make(map[string]bool)
	if b.st == nil || !b.st.HasDB() {
		return inLib
	}
	mbids, err := b.st.Tracks().ListAllOwnedReleaseMBIDs(ctx)
	if err != nil {
		return inLib
	}
	for _, rm := range mbids {
		if norm := domain.NormalizeMBID(rm); norm != "" {
			inLib[norm] = true
		}
	}
	return inLib
}

func selectReleaseGroupEdition(selectedReleaseMBID, primaryReleaseMBID string, editions []domain.Release, inLib map[string]bool) string {
	if selectedReleaseMBID != "" || len(editions) == 0 {
		return selectedReleaseMBID
	}
	if primaryReleaseMBID != "" {
		for _, ed := range editions {
			if domain.NormalizeMBID(ed.MBID) == primaryReleaseMBID {
				return primaryReleaseMBID
			}
		}
	}
	var ownedCands []domain.Release
	for _, ed := range editions {
		if inLib[domain.NormalizeMBID(ed.MBID)] {
			ownedCands = append(ownedCands, ed)
		}
	}
	if bestOwned, ok := mb.SelectBestRelease(ownedCands); ok {
		return domain.NormalizeMBID(bestOwned.MBID)
	}
	if best, ok := mb.SelectBestRelease(editions); ok {
		return domain.NormalizeMBID(best.MBID)
	}
	return ""
}

func (b *StoreBackend) buildEmptyReleaseGroupView(ctx context.Context, rgMBID string, editions []domain.Release, inLib map[string]bool, syncing bool) ReleaseDetailView {
	detail := ReleaseDetailView{
		Release:            domain.Release{ReleaseGroupMBID: rgMBID, Title: "Release Group " + rgMBID},
		ReleaseGroupMBID:   rgMBID,
		IsReleaseGroupView: true,
		CoverURL:           "/covers/" + rgMBID,
		Editions:           editions,
		InLibraryEditions:  inLib,
		Syncing:            syncing,
	}
	if rg, ok, err := b.getRGMetadataFromDBOrCache(ctx, rgMBID); err == nil && ok {
		detail.Release.Title = domain.FirstNonEmpty(rg.Title, detail.Release.Title)
		detail.Release.ArtistCredit = rg.ArtistCredit
		detail.Release.ReleaseDate = rg.FirstReleaseDate
		detail.ReleaseType = rg.PrimaryType
	}
	return detail
}

func (b *StoreBackend) getRGMetadataFromDBOrCache(ctx context.Context, rgMBID string) (domain.ReleaseGroup, bool, error) {
	if b.st == nil || !b.st.HasDB() {
		return domain.ReleaseGroup{}, false, nil
	}
	row, ok, err := b.st.Artists().GetReleaseGroup(ctx, rgMBID)
	if err != nil || !ok {
		return domain.ReleaseGroup{}, false, err
	}
	return domain.ReleaseGroup{
		MBID:             row.MBID,
		ArtistMBID:       row.ArtistMBID,
		Title:            row.Title,
		PrimaryType:      row.PrimaryType,
		SecondaryTypes:   row.SecondaryTypes,
		FirstReleaseDate: row.FirstReleaseDate,
	}, true, nil
}

func (b *StoreBackend) triggerReleaseGroupSyncAsync(ctx context.Context, rgMBID string) bool {
	if b.catalog == nil || !domain.IsValidMBID(rgMBID) {
		return false
	}
	key := "rg:" + rgMBID
	b.cat.mu.Lock()
	if b.cat.relSyncChecked == nil {
		b.cat.relSyncChecked = make(map[string]time.Time)
	}
	if b.cat.relSyncRunning[key] > 0 {
		b.cat.mu.Unlock()
		return true
	}
	if last, ok := b.cat.relSyncChecked[key]; ok && time.Since(last) < rgEntityCacheTTL {
		b.cat.mu.Unlock()
		return false
	}
	b.cat.setRelSyncRunningLocked(key, true)
	b.cat.mu.Unlock()

	b.goTracked(ctx, func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), 20*time.Second)
		defer cancel()
		synced := false
		defer func() {
			b.cat.mu.Lock()
			b.cat.setRelSyncRunningLocked(key, false)
			if synced {
				b.cat.relSyncChecked[key] = time.Now()
			} else {
				const relSyncErrorBackoff = 2 * time.Minute
				b.cat.relSyncChecked[key] = time.Now().Add(-(rgEntityCacheTTL - relSyncErrorBackoff))
			}
			b.cat.mu.Unlock()
		}()
		eds, err := b.catalog.GetReleaseGroupReleases(ctx, rgMBID)
		if err != nil || len(eds) == 0 {
			return
		}
		synced = true
		for i := range eds {
			eds[i].MBID = domain.NormalizeMBID(eds[i].MBID)
			if b.st != nil && b.st.HasDB() && domain.IsValidMBID(eds[i].MBID) {
				_ = b.st.Artists().UpsertRelease(ctx, eds[i], rgMBID)
			}
		}
		eds = mb.SortReleasesByPriority(eds)
		_ = stateSet(ctx, b, "mb_rg_editions:"+rgMBID, eds)
		_ = store.PutEntityCacheJSON(ctx, b.st, store.EntityCacheKindReleaseGroup, rgMBID, eds)
		if best, ok := mb.SelectBestRelease(eds); ok {
			if rel, rErr := b.catalog.GetRelease(ctx, best.MBID); rErr == nil && rel.MBID != "" {
				meta := cachedReleaseMeta{Release: rel, Editions: eds, CheckedAt: time.Now().UTC()}
				b.cat.mu.Lock()
				b.cat.putRelCacheLocked(best.MBID, meta, time.Now())
				b.cat.mu.Unlock()
				_ = stateSet(ctx, b, "mb_release_cache:"+best.MBID, meta)
				_ = store.PutEntityCacheJSON(ctx, b.st, store.EntityCacheKindRelease, best.MBID, meta)
			}
		}
	})
	return true
}

type cachedReleaseMeta struct {
	Release   domain.Release   `json:"release"`
	Editions  []domain.Release `json:"editions"`
	CheckedAt time.Time        `json:"checked_at"`
}

// GetReleaseDetail implements GetReleaseDetail.
func (b *StoreBackend) GetReleaseDetail(ctx context.Context, mbid string) (ReleaseDetailView, error) {
	mbid = domain.NormalizeMBID(mbid)
	detail := ReleaseDetailView{
		Release:  domain.Release{MBID: mbid, Title: "Release " + mbid},
		CoverURL: "/covers/" + mbid,
	}

	hasFreshMBCache := b.loadCachedReleaseMeta(ctx, mbid, &detail)
	needProbe := b.populateReleaseFromDB(ctx, mbid, &detail)
	if len(needProbe) > 0 {
		b.probePathsAsync(ctx, needProbe)
	}
	if b.catalog != nil && !hasFreshMBCache && len(detail.Tracks) == 0 {
		detail.Syncing = b.triggerReleaseSyncAsync(ctx, mbid)
	}
	if b.cat.isRelSyncRunning(mbid) {
		detail.Syncing = true
	}
	if syncErr := b.cat.popRelSyncErr(mbid); syncErr != "" {
		detail.SyncError = syncErr
	}

	mergeMissingManifestTracks(&detail)
	sortReleaseDetailTracks(detail.Tracks)
	b.populateReleaseEditionsAndDisk(ctx, &detail)
	detail.ReleaseGroupMBID = detail.Release.ReleaseGroupMBID
	detail.RemoteReleaseMBID = mbid
	detail.RemoteReleaseGroupMBID = detail.ReleaseGroupMBID
	detail.RemoteURL = canonicalAlbumURL(detail.ReleaseGroupMBID, mbid, 0)
	if detail.FirstTrackID == 0 {
		for _, tr := range detail.Tracks {
			if tr.Owned && tr.ID > 0 {
				detail.FirstTrackID = tr.ID
				break
			}
		}
	}
	if detail.FirstTrackID > 0 {
		detail.LocalURL = localAlbumURL(detail.FirstTrackID)
	}
	if lp, cov, _ := b.ResolveCover(ctx, detail.Release.MBID); lp != "" || len(cov) > 0 {
		detail.LocalHasCover = true
	}
	if b.HasCachedRemoteCoverForIDs(ctx, detail.Release.MBID, detail.ReleaseGroupMBID) {
		detail.CAAHasCover = true
	} else if b.isCAAKnownMissing(ctx, detail.Release.MBID) {
		detail.CAAKnownMissing = true
	}
	return detail, nil
}

func (b *StoreBackend) loadCachedReleaseMeta(ctx context.Context, mbid string, detail *ReleaseDetailView) bool {
	b.cat.mu.RLock()
	cached, ok := b.cat.relCache[mbid]
	b.cat.mu.RUnlock()
	stale := false
	if !ok {
		if found, s := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindRelease, mbid, releaseEntityCacheTTL, &cached); found {
			ok = true
			stale = s
		} else if foundLegacy, _ := b.getStateJSON(ctx, "mb_release_cache:"+mbid, &cached); foundLegacy {
			ok = true
		}
		if !ok {
			return false
		}
		b.cat.mu.Lock()
		b.cat.putRelCacheLocked(mbid, cached, time.Now())
		b.cat.mu.Unlock()
	}
	if cached.Release.MBID != "" {
		detail.Release = cached.Release
	}
	detail.Editions = cached.Editions
	return !stale && time.Since(cached.CheckedAt) < releaseEntityCacheTTL
}

func (b *StoreBackend) populateReleaseFromDB(ctx context.Context, mbid string, detail *ReleaseDetailView) []string {
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	if detail.Release.Title == "" || detail.Release.Title == "Release "+mbid {
		if relRow, ok, err := b.st.Artists().GetRelease(ctx, mbid); err == nil && ok {
			applyDBReleaseRow(&detail.Release, relRow)
		}
	}
	rows, err := b.st.Tracks().ListTracksByReleaseMBID(ctx, detail.Release.MBID)
	if err != nil {
		return nil
	}
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	var needProbe []string
	for _, r := range rows {
		tr := buildTrackRowFromDB(detail.Release.MBID, mbid, r, prof, detail)
		if tr.ReadOnly {
			detail.HasReadOnly = true
		} else {
			detail.HasWritable = true
		}
		if r.BitrateKbps == 0 && r.SampleRate == 0 && b.tagBackend != nil {
			needProbe = append(needProbe, tr.Path)
		}
		detail.Tracks = append(detail.Tracks, tr)
	}
	return needProbe
}

func applyDBReleaseRow(rel *domain.Release, relRow store.ReleaseRow) {
	if strings.TrimSpace(relRow.Title) != "" {
		rel.Title = relRow.Title
	}
	if strings.TrimSpace(relRow.ArtistCredit) != "" {
		rel.ArtistCredit = relRow.ArtistCredit
	}
	rel.Country = relRow.Country
	rel.Status = relRow.Status
	rel.Format = relRow.Format
	rel.ReleaseDate = relRow.ReleaseDate
	rel.CatalogNumber = relRow.CatalogNumber
	rel.Label = relRow.Label
	rel.ReleaseGroupMBID = relRow.ReleaseGroupMBID
}

func buildTrackRowFromDB(releaseMBID, mbid string, r store.LibraryTrackRow, prof judge.QualityProfile, detail *ReleaseDetailView) TrackRow {
	tr := TrackRow{
		ID:               r.ID,
		Path:             r.Path,
		RecordingMBID:    r.RecordingMBID,
		ArtistCredit:     r.ArtistCredit,
		Title:            r.TrackTitle,
		DiscNumber:       r.DiscNumber,
		TrackNumber:      r.TrackNumber,
		DurationMS:       r.DurationMS,
		ReadOnly:         r.ReadOnly,
		LyricStatus:      r.LyricStatus,
		IgnoreCutoff:     r.IgnoreCutoff,
		IgnoreMBMatching: r.IgnoreMBMatching,
		ReleaseTrackMBID: r.ReleaseTrackMBID,
		Owned:            true,
		ReleaseMBID:      releaseMBID,
	}
	if tr.Title == "" {
		tr.Title = strings.TrimSuffix(filepath.Base(tr.Path), filepath.Ext(tr.Path))
	}
	if (detail.Release.Title == "" || detail.Release.Title == "Release "+mbid) && strings.TrimSpace(r.AlbumTitle) != "" {
		detail.Release.Title = r.AlbumTitle
	}
	if detail.Release.ArtistCredit == "" {
		detail.Release.ArtistCredit = domain.FirstNonEmpty(strings.TrimSpace(r.AlbumArtist), strings.TrimSpace(tr.ArtistCredit))
	}
	tier := judge.ClassifyAdvertisedQuality(tr.Path, r.BitrateKbps, r.BitDepth, r.SampleRate)
	tr.QualityLabel = string(tier)
	tr.NeedsUpgrade = !MeetsQualityCutoff(tier, prof)
	return tr
}

func collectReleaseAliasMaps(tracks []domain.TrackManifest) (aliasBySlot, aliasByRec map[string]string) {
	aliasBySlot = make(map[string]string, len(tracks))
	aliasByRec = make(map[string]string, len(tracks))
	for _, mt := range tracks {
		firstAlias := ""
		for _, a := range mt.Aliases {
			if t := strings.TrimSpace(a); t != "" && !strings.EqualFold(t, strings.TrimSpace(mt.Title)) {
				firstAlias = t
				break
			}
		}
		if firstAlias == "" {
			continue
		}
		if mt.Position > 0 {
			aliasBySlot[fmt.Sprintf("%d:%d", max(1, mt.DiscNumber), mt.Position)] = firstAlias
		}
		if rec := domain.NormalizeMBID(mt.RecordingMBID); rec != "" {
			aliasByRec[rec] = firstAlias
		}
	}
	return aliasBySlot, aliasByRec
}

func manifestTrackMatchScore(mt domain.TrackManifest, lt TrackRow) float64 {
	mtDisc := max(1, mt.DiscNumber)
	mtRec := domain.NormalizeMBID(mt.RecordingMBID)
	ltRec := domain.NormalizeMBID(lt.RecordingMBID)
	var w float64
	switch {
	case mtRec != "" && ltRec != "" && mtRec == ltRec:
		w = 1.0
	case mt.Position > 0 && lt.TrackNumber == mt.Position && max(1, lt.DiscNumber) == mtDisc:
		w = 0.85
	case matcher.MatchEquivalent(mt.Title, lt.Title):
		w = 0.65
	}
	if w <= 0 || mt.DurationMS <= 0 || lt.DurationMS <= 0 {
		return w
	}
	diff := mt.DurationMS - lt.DurationMS
	if diff < 0 {
		diff = -diff
	}
	if diff <= 5000 {
		w += 0.15
	}
	return w
}

func pairManifestWithLocalTracks(detail *ReleaseDetailView) map[int]bool {
	pairedManifest := make(map[int]bool)
	if len(detail.Tracks) == 0 || len(detail.Release.Tracks) == 0 {
		return pairedManifest
	}
	edges := make([][]matcher.PairEdge, len(detail.Release.Tracks))
	for ti, mt := range detail.Release.Tracks {
		for fi, lt := range detail.Tracks {
			if w := manifestTrackMatchScore(mt, lt); w > 0 {
				edges[ti] = append(edges[ti], matcher.PairEdge{TrackIndex: ti, FileIndex: fi, Score: w})
			}
		}
	}
	pairing := matcher.PairTracksWithFiles(edges, len(detail.Tracks))
	for _, pair := range pairing.Pairs {
		ti, fi := pair.TrackIndex, pair.FileIndex
		if ti < 0 || ti >= len(detail.Release.Tracks) || fi < 0 || fi >= len(detail.Tracks) {
			continue
		}
		pairedManifest[ti] = true
		mt := detail.Release.Tracks[ti]
		lt := &detail.Tracks[fi]
		if mt.DurationMS > 0 && lt.DurationMS > 0 {
			diff := mt.DurationMS - lt.DurationMS
			if diff < 0 {
				diff = -diff
			}
			if diff > 15000 {
				lt.MismatchNote = "Duration mismatch"
			}
		}
		if lt.MismatchNote == "" && lt.NeedsUpgrade {
			lt.MismatchNote = "Below cutoff"
		}
	}
	return pairedManifest
}

func mergeMissingManifestTracks(detail *ReleaseDetailView) {
	if len(detail.Release.Tracks) == 0 {
		return
	}
	aliasBySlot, aliasByRec := collectReleaseAliasMaps(detail.Release.Tracks)
	ownedSlots := make(map[string]bool)
	ownedRecs := make(map[string]bool)
	pairedManifest := pairManifestWithLocalTracks(detail)

	for i := range detail.Tracks {
		tr := &detail.Tracks[i]
		if tr.TrackNumber > 0 {
			k := fmt.Sprintf("%d:%d", max(1, tr.DiscNumber), tr.TrackNumber)
			ownedSlots[k] = true
			if tr.AliasTitle == "" {
				tr.AliasTitle = aliasBySlot[k]
			}
		}
		if tr.RecordingMBID != "" {
			norm := domain.NormalizeMBID(tr.RecordingMBID)
			ownedRecs[norm] = true
			if tr.AliasTitle == "" {
				tr.AliasTitle = aliasByRec[norm]
			}
		}
		if tr.AliasTitle != "" {
			detail.HasAliases = true
		}
	}
	for ti, mt := range detail.Release.Tracks {
		d := max(1, mt.DiscNumber)
		k := fmt.Sprintf("%d:%d", d, mt.Position)
		if pairedManifest[ti] || (mt.Position > 0 && ownedSlots[k]) || (mt.RecordingMBID != "" && ownedRecs[domain.NormalizeMBID(mt.RecordingMBID)]) {
			continue
		}
		aliasTitle := domain.FirstNonEmpty(aliasBySlot[k], aliasByRec[domain.NormalizeMBID(mt.RecordingMBID)])
		if aliasTitle != "" {
			detail.HasAliases = true
		}
		detail.Tracks = append(detail.Tracks, TrackRow{
			DiscNumber:    d,
			TrackNumber:   mt.Position,
			Title:         mt.Title,
			AliasTitle:    aliasTitle,
			ArtistCredit:  mt.ArtistCredit,
			DurationMS:    mt.DurationMS,
			RecordingMBID: mt.RecordingMBID,
			ReleaseMBID:   detail.Release.MBID,
			Owned:         false,
		})
	}
}

func sortReleaseDetailTracks(tracks []TrackRow) {
	sort.Slice(tracks, func(i, j int) bool {
		if tracks[i].DiscNumber != tracks[j].DiscNumber {
			return tracks[i].DiscNumber < tracks[j].DiscNumber
		}
		if tracks[i].TrackNumber != tracks[j].TrackNumber {
			return tracks[i].TrackNumber < tracks[j].TrackNumber
		}
		return tracks[i].ID < tracks[j].ID
	})
	hasMultiDisc := false
	for _, tr := range tracks {
		if tr.DiscNumber > 1 {
			hasMultiDisc = true
			break
		}
	}
	for i := range tracks {
		tracks[i].ShowDiscHeader = hasMultiDisc && (i == 0 || tracks[i].DiscNumber != tracks[i-1].DiscNumber)
	}
}

func (b *StoreBackend) populateReleaseEditionsAndDisk(ctx context.Context, detail *ReleaseDetailView) {
	if len(detail.Editions) == 0 && domain.IsValidMBID(detail.Release.ReleaseGroupMBID) {
		var cachedEds []domain.Release
		if ok, _ := b.getCachedStateJSON(ctx, "mb_rg_editions:"+detail.Release.ReleaseGroupMBID, releaseCacheTTL, &cachedEds); ok && len(cachedEds) > 0 {
			detail.Editions = cachedEds
		}
	}
	if len(detail.Editions) > 0 && b.st != nil && b.st.HasDB() {
		inLib := make(map[string]bool)
		if mbids, qErr := b.st.Tracks().ListAllOwnedReleaseMBIDs(ctx); qErr == nil {
			for _, rm := range mbids {
				if rm != "" {
					inLib[domain.NormalizeMBID(rm)] = true
				}
			}
		}
		detail.InLibraryEditions = inLib
	}
	ownedSet := make(map[string]bool, len(detail.Tracks))
	var sampleDir string
	for _, tr := range detail.Tracks {
		if tr.Path != "" {
			ownedSet[filepath.Clean(tr.Path)] = true
			if sampleDir == "" && !tr.ReadOnly {
				sampleDir = filepath.Dir(tr.Path)
			}
		}
	}
	if sampleDir == "" {
		return
	}
	entries, dErr := os.ReadDir(sampleDir)
	if dErr != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() || !matcher.IsAudioFile(ent.Name()) {
			continue
		}
		full := filepath.Clean(filepath.Join(sampleDir, ent.Name()))
		if !ownedSet[full] {
			detail.DiskFiles = append(detail.DiskFiles, full)
		}
	}
}

func (b *StoreBackend) probePathsAsync(ctx context.Context, paths []string) {
	if b.tagBackend == nil || len(paths) == 0 {
		return
	}
	b.cat.mu.Lock()
	if b.cat.relSyncChecked == nil {
		b.cat.relSyncChecked = make(map[string]time.Time)
	}
	var todo []string
	for _, p := range paths {
		key := "probe:" + p
		if b.cat.relSyncRunning[key] > 0 || time.Since(b.cat.relSyncChecked[key]) < 5*time.Minute {
			continue
		}
		b.cat.setRelSyncRunningLocked(key, true)
		todo = append(todo, p)
	}
	b.cat.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	b.goTracked(ctx, func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(bgCtx, 2*time.Minute)
		defer cancel()
		doneIdx := 0
		defer func() {
			b.cat.mu.Lock()
			for i := doneIdx; i < len(todo); i++ {
				b.cat.setRelSyncRunningLocked("probe:"+todo[i], false)
			}
			b.cat.mu.Unlock()
		}()
		for i, p := range todo {
			if ctx.Err() != nil {
				break
			}
			if tags, err := b.tagBackend.ReadTags(ctx, p); err == nil {
				b.upsertTrackMeta(ctx, p, tags, 0)
			}
			b.cat.mu.Lock()
			b.cat.setRelSyncRunningLocked("probe:"+p, false)
			b.cat.relSyncChecked["probe:"+p] = time.Now()
			b.cat.mu.Unlock()
			doneIdx = i + 1
		}
	})
}

func (b *StoreBackend) triggerReleaseSyncAsync(ctx context.Context, mbid string) bool {
	if b.catalog == nil || mbid == "" {
		return false
	}
	b.cat.mu.Lock()
	if b.cat.relSyncChecked == nil {
		b.cat.relSyncChecked = make(map[string]time.Time)
	}
	if b.cat.relSyncRunning[mbid] > 0 {
		b.cat.mu.Unlock()
		return true
	}
	if last, ok := b.cat.relSyncChecked[mbid]; ok && time.Since(last) < releaseCacheTTL {
		b.cat.mu.Unlock()
		return false
	}
	b.cat.setRelSyncRunningLocked(mbid, true)
	b.cat.mu.Unlock()

	b.goTracked(ctx, func(bgCtx context.Context) {
		ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), 15*time.Second)
		defer cancel()
		synced := false
		defer func() {
			b.cat.mu.Lock()
			b.cat.setRelSyncRunningLocked(mbid, false)
			if synced {
				b.cat.relSyncChecked[mbid] = time.Now()
			} else {
				const relSyncErrorBackoff = 2 * time.Minute
				b.cat.relSyncChecked[mbid] = time.Now().Add(-(releaseCacheTTL - relSyncErrorBackoff))
			}
			b.cat.mu.Unlock()
		}()

		_, _ = store.RunWithRefreshLease(
			ctx,
			b.st,
			"release:"+mbid,
			store.NewLeaseOwnerID("release-sync"),
			store.DefaultRefreshLeaseTTL,
			store.DefaultRefreshLeaseRenewInterval,
			func(leaseCtx context.Context) error {
				synced = b.runReleaseSync(leaseCtx, mbid)
				return nil
			},
		)
	})
	return true
}

func (b *StoreBackend) knownReleaseGroupForRelease(ctx context.Context, releaseMBID string) string {
	normRel := domain.NormalizeMBID(releaseMBID)
	if b.st != nil && b.st.HasDB() {
		if row, ok, err := b.st.Artists().GetRelease(ctx, normRel); err == nil && ok {
			rg := domain.NormalizeMBID(row.ReleaseGroupMBID)
			if domain.IsValidMBID(rg) && rg != normRel {
				return rg
			}
		}
	}
	b.cat.mu.Lock()
	if cached, ok := b.cat.relCache[normRel]; ok {
		rg := domain.NormalizeMBID(cached.Release.ReleaseGroupMBID)
		if domain.IsValidMBID(rg) && rg != normRel {
			b.cat.mu.Unlock()
			return rg
		}
	}
	b.cat.mu.Unlock()
	return ""
}

func (b *StoreBackend) fetchReleaseForSync(ctx context.Context, mbid string) domain.Release {
	r, err := b.catalog.GetRelease(ctx, mbid)
	if err == nil && r.MBID != "" {
		return r
	}
	if err == nil {
		return domain.Release{}
	}
	var apiErr *mb.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		log.Printf("WARN release sync %s: %v", mbid, err)
		return domain.Release{}
	}
	rgMBID := b.knownReleaseGroupForRelease(ctx, mbid)
	if rgMBID == "" {
		log.Printf("WARN release sync %s: %v", mbid, err)
		return domain.Release{}
	}
	rgRel, rgErr := b.catalog.ResolveBestRelease(ctx, rgMBID)
	if rgErr != nil {
		log.Printf("WARN release sync fallback %s (rg=%s): %v", mbid, rgMBID, rgErr)
		return domain.Release{}
	}
	return rgRel
}

func (b *StoreBackend) runReleaseSync(ctx context.Context, mbid string) bool {
	rel := b.fetchReleaseForSync(ctx, mbid)
	if rel.MBID == "" {
		return false
	}
	var eds []domain.Release
	if domain.IsValidMBID(rel.ReleaseGroupMBID) {
		if list, lErr := b.catalog.GetReleaseGroupReleases(ctx, rel.ReleaseGroupMBID); lErr == nil {
			eds = list
		}
	}
	if worker.NeedsCanonicalTracklist(rel) && len(eds) > 0 {
		if best, ok := mb.SelectBestRelease(eds); ok && domain.IsValidMBID(best.MBID) {
			if officialRel, oErr := b.catalog.GetRelease(ctx, best.MBID); oErr == nil && len(officialRel.Tracks) > 0 {
				rel = worker.MergeCanonicalTracklist(rel, officialRel)
			}
		}
	}
	meta := cachedReleaseMeta{
		Release:   rel,
		Editions:  eds,
		CheckedAt: time.Now().UTC(),
	}
	b.cat.mu.Lock()
	b.cat.putRelCacheLocked(mbid, meta, time.Now())
	b.cat.mu.Unlock()
	_ = stateSet(ctx, b, "mb_release_cache:"+mbid, meta)
	_ = store.PutEntityCacheJSON(ctx, b.st, store.EntityCacheKindRelease, mbid, meta)
	if b.st != nil && b.st.HasDB() && domain.IsValidMBID(rel.ReleaseGroupMBID) {
		_ = b.st.Artists().UpsertRelease(ctx, rel, rel.ReleaseGroupMBID)
	}
	if domain.IsValidMBID(rel.ReleaseGroupMBID) && len(eds) > 0 {
		_ = stateSet(ctx, b, "mb_rg_editions:"+rel.ReleaseGroupMBID, eds)
		_ = store.PutEntityCacheJSON(ctx, b.st, store.EntityCacheKindReleaseGroup, rel.ReleaseGroupMBID, eds)
	}
	return true
}

// RefreshReleaseDetail implements RefreshReleaseDetail.
func (b *StoreBackend) RefreshReleaseDetail(ctx context.Context, mbid string) error {
	mbid = domain.NormalizeMBID(mbid)
	b.cat.mu.Lock()
	if b.cat.relSyncChecked != nil {
		delete(b.cat.relSyncChecked, mbid)
	}
	b.cat.mu.Unlock()
	b.triggerReleaseSyncAsync(ctx, mbid)
	return nil
}

// ResolveAlbumRef resolves a seed track ID into a stable AlbumRef value.
func (b *StoreBackend) ResolveAlbumRef(ctx context.Context, trackID int64) (domain.AlbumRef, error) {
	if b.st == nil || !b.st.HasDB() {
		return domain.AlbumRef{}, fmt.Errorf("store unavailable")
	}
	tr, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil {
		return domain.AlbumRef{}, err
	}
	if !ok {
		return domain.AlbumRef{}, store.ErrNotFound
	}
	return domain.AlbumRef{
		ReleaseMBID:      domain.NormalizeMBID(tr.ReleaseMBID),
		ReleaseGroupMBID: domain.NormalizeMBID(tr.ReleaseGroupMBID),
		LocalKey:         filepath.ToSlash(tagger.AlbumGroupDir(tr.Path)),
		TrackID:          trackID,
	}, nil
}

// GetLocalAlbumDetail implements GetLocalAlbumDetail.
func (b *StoreBackend) GetLocalAlbumDetail(ctx context.Context, ref domain.AlbumRef) (ReleaseDetailView, error) {
	ref = ref.Normalized()
	if b.st == nil || !b.st.HasDB() {
		return ReleaseDetailView{LocalAlbum: true}, fmt.Errorf("store unavailable")
	}

	var rows []store.LibraryTrackRow
	var seedRow store.LibraryTrackRow
	var dir string

	if ref.LocalKey != "" {
		dir = filepath.FromSlash(ref.LocalKey)
		var err error
		rows, err = b.st.Tracks().ListTracksByFolderPrefix(ctx, ensureTrailingSlash(filepath.ToSlash(dir)))
		if err != nil {
			return ReleaseDetailView{LocalAlbum: true}, err
		}
		if len(rows) > 0 {
			seedRow = rows[0]
		}
	}
	if len(rows) == 0 && ref.TrackID > 0 {
		var ok bool
		var err error
		seedRow, ok, err = b.st.Tracks().GetTrackByID(ctx, ref.TrackID)
		if err != nil {
			return ReleaseDetailView{LocalAlbum: true}, err
		}
		if !ok {
			return ReleaseDetailView{LocalAlbum: true}, store.ErrNotFound
		}
		dir = tagger.AlbumGroupDir(seedRow.Path)
		rows, err = b.st.Tracks().ListTracksByFolderPrefix(ctx, ensureTrailingSlash(filepath.ToSlash(dir)))
		if err == nil && len(rows) == 0 {
			rows, err = b.st.Tracks().ListTracksByFolderPrefix(ctx, ensureTrailingSlash(filepath.ToSlash(filepath.Dir(seedRow.Path))))
		}
		if err != nil {
			return ReleaseDetailView{LocalAlbum: true}, err
		}
	}
	if len(rows) == 0 {
		if domain.IsValidMBID(ref.ReleaseMBID) {
			return b.GetReleaseDetail(ctx, ref.ReleaseMBID)
		}
		return ReleaseDetailView{LocalAlbum: true}, store.ErrNotFound
	}

	var detail ReleaseDetailView
	detail.LocalAlbum = true
	detail.FirstTrackID = seedRow.ID
	detail.LocalURL = localAlbumURL(seedRow.ID)
	detail.CoverURL = fmt.Sprintf("/covers/track/%d", seedRow.ID)

	seedAlbum := seedRow.AlbumTitle
	seedArtist := seedRow.AlbumArtist
	if seedArtist == "" {
		seedArtist = seedRow.ArtistCredit
	}
	detail.Release.Title = seedAlbum
	if detail.Release.Title == "" {
		detail.Release.Title = filepath.Base(dir)
	}
	detail.Release.ArtistCredit = seedArtist
	if detail.Release.ArtistCredit == "" {
		detail.Release.ArtistCredit = "Unknown Artist"
	}

	b.populateLocalAlbumTracks(ctx, dir, seedRow, rows, &detail)
	b.resolveLocalAlbumRemoteMeta(ctx, &detail, seedRow)
	b.autoMatchLocalAlbum(ctx, &detail)
	sortLocalAlbumTracks(detail.Tracks)
	return detail, nil
}

// ScoreReleaseTracklistMatch scores how well local tracks match a candidate MusicBrainz Release
// using Recording MBIDs, track count, and track durations.
func ScoreReleaseTracklistMatch(tracks []TrackRow, rel domain.Release) int {
	if len(tracks) == 0 || len(rel.Tracks) == 0 {
		return 0
	}
	score := 40
	if len(tracks) != len(rel.Tracks) {
		diff := len(tracks) - len(rel.Tracks)
		if diff < 0 {
			diff = -diff
		}
		score = -diff * 15
	}
	recIndex := make(map[string]domain.TrackManifest, len(rel.Tracks))
	for _, mt := range rel.Tracks {
		if r := domain.NormalizeMBID(mt.RecordingMBID); r != "" {
			recIndex[r] = mt
		}
	}
	for i, lt := range tracks {
		score += scoreLocalTrackAgainstRelease(i, lt, rel.Tracks, recIndex)
	}
	return score
}

func scoreLocalTrackAgainstRelease(idx int, lt TrackRow, relTracks []domain.TrackManifest, recIndex map[string]domain.TrackManifest) int {
	if r := domain.NormalizeMBID(lt.RecordingMBID); r != "" {
		if mt, ok := recIndex[r]; ok {
			if durationCloseMS(lt.DurationMS, mt.DurationMS) {
				return 35
			}
			return 25
		}
	}
	if idx < len(relTracks) && durationCloseMS(lt.DurationMS, relTracks[idx].DurationMS) {
		return 8
	}
	return 0
}

func durationCloseMS(a, b int) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 3000
}

func (b *StoreBackend) autoMatchLocalAlbum(ctx context.Context, detail *ReleaseDetailView) {
	if detail == nil || detail.RemoteReleaseMBID != "" || len(detail.Tracks) == 0 || detail.IgnoreMBMatching {
		return
	}
	if !domain.IsValidMBID(detail.RemoteReleaseGroupMBID) {
		return
	}
	editions, _ := b.loadReleaseGroupEditions(ctx, detail.RemoteReleaseGroupMBID)
	if len(editions) == 0 && b.catalog != nil {
		if fetched, err := b.catalog.GetReleaseGroupReleases(ctx, detail.RemoteReleaseGroupMBID); err == nil && len(fetched) > 0 {
			editions = fetched
		}
	}
	if len(editions) == 0 {
		return
	}
	var best domain.Release
	bestScore := 0
	for _, ed := range editions {
		sc := ScoreReleaseTracklistMatch(detail.Tracks, ed)
		if sc > bestScore {
			bestScore = sc
			best = ed
		}
	}
	if bestScore < 40 || !domain.IsValidMBID(best.MBID) {
		return
	}
	paths := make([]string, 0, len(detail.Tracks))
	for _, tr := range detail.Tracks {
		if strings.TrimSpace(tr.Path) != "" {
			paths = append(paths, tr.Path)
		}
	}
	if len(paths) == 0 {
		return
	}
	if err := b.matchAlbumPathsToRelease(ctx, paths, best.MBID); err == nil {
		detail.RemoteReleaseMBID = domain.NormalizeMBID(best.MBID)
		detail.RemoteURL = canonicalAlbumURL(detail.RemoteReleaseGroupMBID, detail.RemoteReleaseMBID, 0)
	}
}

func ensureTrailingSlash(p string) string {
	if !strings.HasSuffix(p, "/") {
		return p + "/"
	}
	return p
}

func (b *StoreBackend) populateLocalAlbumTracks(ctx context.Context, dir string, seedRow store.LibraryTrackRow, rows []store.LibraryTrackRow, detail *ReleaseDetailView) {
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	for _, tr := range mapStoreTracksToWeb(ctx, rows, QualityProfileForRule(defRule)) {
		if tagger.AlbumGroupDir(tr.Path) != dir {
			continue
		}
		if seedRow.AlbumTitle != "" && tr.AlbumTitle != "" && !strings.EqualFold(tr.AlbumTitle, seedRow.AlbumTitle) {
			continue
		}
		if tr.ReadOnly {
			detail.HasReadOnly = true
		} else {
			detail.HasWritable = true
		}
		if detail.RemoteReleaseMBID == "" && domain.IsValidMBID(tr.ReleaseMBID) {
			detail.RemoteReleaseMBID = domain.NormalizeMBID(tr.ReleaseMBID)
		}
		if detail.RemoteReleaseGroupMBID == "" && domain.IsValidMBID(tr.ReleaseGroupMBID) && domain.NormalizeMBID(tr.ReleaseGroupMBID) != detail.RemoteReleaseMBID {
			detail.RemoteReleaseGroupMBID = domain.NormalizeMBID(tr.ReleaseGroupMBID)
		}
		detail.Tracks = append(detail.Tracks, tr.TrackRow)
	}
	if len(detail.Tracks) > 0 {
		allIgnored := true
		for _, tr := range detail.Tracks {
			if !tr.IgnoreMBMatching {
				allIgnored = false
				break
			}
		}
		detail.IgnoreMBMatching = allIgnored
	}
}

func (b *StoreBackend) resolveLocalAlbumRemoteMeta(ctx context.Context, detail *ReleaseDetailView, seedRow store.LibraryTrackRow) {
	if detail.RemoteReleaseMBID == "" && domain.IsValidMBID(seedRow.ReleaseMBID) {
		detail.RemoteReleaseMBID = domain.NormalizeMBID(seedRow.ReleaseMBID)
	}
	if detail.RemoteReleaseGroupMBID == "" && domain.IsValidMBID(seedRow.ReleaseGroupMBID) && domain.NormalizeMBID(seedRow.ReleaseGroupMBID) != detail.RemoteReleaseMBID {
		detail.RemoteReleaseGroupMBID = domain.NormalizeMBID(seedRow.ReleaseGroupMBID)
	}
	if detail.RemoteReleaseMBID != "" && detail.RemoteReleaseGroupMBID == "" {
		if relRow, found, rErr := b.st.Artists().GetRelease(ctx, detail.RemoteReleaseMBID); rErr == nil && found {
			rg := domain.NormalizeMBID(relRow.ReleaseGroupMBID)
			if domain.IsValidMBID(rg) && rg != detail.RemoteReleaseMBID {
				detail.RemoteReleaseGroupMBID = rg
			}
		}
	}
	if domain.IsValidMBID(detail.RemoteReleaseGroupMBID) || domain.IsValidMBID(detail.RemoteReleaseMBID) {
		detail.RemoteURL = canonicalAlbumURL(detail.RemoteReleaseGroupMBID, detail.RemoteReleaseMBID, 0)
	}
}

func sortLocalAlbumTracks(tracks []TrackRow) {
	sort.Slice(tracks, func(i, j int) bool {
		if tracks[i].DiscNumber != tracks[j].DiscNumber {
			return tracks[i].DiscNumber < tracks[j].DiscNumber
		}
		if tracks[i].TrackNumber != tracks[j].TrackNumber {
			return tracks[i].TrackNumber < tracks[j].TrackNumber
		}
		return tracks[i].ID < tracks[j].ID
	})
}

const maxRelCacheEntries = 256

func pruneStateMap[V any](m map[string]V, capLimit int, keepKey string) {
	if capLimit <= 0 || len(m) <= capLimit {
		return
	}
	for k := range m {
		if k == keepKey {
			continue
		}
		delete(m, k)
		if len(m) <= capLimit {
			break
		}
	}
}

func (b *StoreBackend) setLoadingNow(key string, now time.Time) {
	b.cat.mu.Lock()
	b.cat.setLoadingNow(key, now)
	b.cat.mu.Unlock()
}
