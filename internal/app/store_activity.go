package app

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
)

// GetActivity returns activity, queue, and history data for the activity page.
func (b *StoreBackend) GetActivity(ctx context.Context, tab, filter string) (ActivityView, error) {
	switch strings.ToLower(strings.TrimSpace(tab)) {
	case "history", "missing", "cutoff", "mbz_sync":
		tab = strings.ToLower(strings.TrimSpace(tab))
	case "mbz", "remote":
		tab = "mbz_sync"
	default:
		tab = "queue"
	}
	filter = strings.TrimSpace(filter)
	fl := strings.ToLower(filter)

	paused, err := b.IsQueuePaused(ctx)
	if err != nil {
		return ActivityView{}, err
	}

	const missingCountTTL = 60 * time.Second
	var (
		queueItems, historyItems []WantedRow
		queueCount, historyCount int
		wantedErr                error
		missing                  []MissingItemRow
		missingCount             int
		cutoffUnmet              []LibraryTrackRow
		cutoffAlbums             []CutoffAlbumGroup
		cutoffCount              int
		mbzSync                  []MBZSyncRow
		mbzReqs                  []MBZRequestRow
		mbzSummary               MBZRequestSummary
		wg                       sync.WaitGroup
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		queueItems, historyItems, queueCount, historyCount, wantedErr = b.loadActivityWantedTab(ctx, tab, fl)
	}()
	go func() {
		defer wg.Done()
		seq := b.currentLibrarySeq()
		if tab != "missing" && fl == "" {
			b.lib.mu.RLock()
			cnt, ok := b.lib.missingCount.getWithSeq(missingCountTTL, seq, time.Now())
			b.lib.mu.RUnlock()
			if ok {
				missingCount = cnt
				return
			}
		}
		loaded := b.loadActivityMissingItems(ctx, fl)
		missingCount = len(loaded)
		if fl == "" {
			b.lib.mu.Lock()
			b.lib.missingCount.setWithSeq(missingCount, seq, time.Now())
			b.lib.mu.Unlock()
		}
		if tab == "missing" {
			missing = loaded
		}
	}()
	go func() {
		defer wg.Done()
		cutoffUnmet, cutoffAlbums, cutoffCount = b.loadActivityCutoffSection(ctx, tab, fl)
	}()
	go func() {
		defer wg.Done()
		if tab == "mbz_sync" {
			mbzSync = b.loadActivityMBZSync(ctx, fl)
		}
		mbzReqs, mbzSummary = LoadMBZRequestLog(ctx, fl)
	}()
	wg.Wait()
	if wantedErr != nil {
		return ActivityView{}, wantedErr
	}

	view := ActivityView{
		Tab:          tab,
		Filter:       filter,
		Paused:       paused,
		QueueCount:   queueCount,
		HistoryCount: historyCount,
		MissingCount: missingCount,
		CutoffCount:  cutoffCount,
		MBZSyncCount: mbzSummary.Total,
		Missing:      missing,
		CutoffUnmet:  cutoffUnmet,
		CutoffAlbums: cutoffAlbums,
		MBZSync:      mbzSync,
		MBZRequests:  mbzReqs,
		MBZSummary:   mbzSummary,
	}
	if tab == "history" {
		view.Items = historyItems
	} else {
		view.Items = queueItems
	}
	return view, nil
}

func (b *StoreBackend) loadActivityCutoffSection(ctx context.Context, tab, fl string) ([]LibraryTrackRow, []CutoffAlbumGroup, int) {
	if tab != "cutoff" {
		return nil, nil, b.cachedBelowCutoffCount(ctx)
	}
	if b.st != nil && b.st.HasDB() && b.peekLibrarySnapshot() == nil {
		grps, _, totalTracks, gErr := b.GetCutoffAlbumsPage(ctx, fl, 1, 50)
		if gErr != nil {
			grps = nil
			totalTracks = 0
		}
		if totalTracks > 0 || fl != "" {
			return nil, grps, totalTracks
		}
		return nil, grps, b.resolveCutoffCount(ctx, fl, totalTracks)
	}
	tracks := b.loadActivityCutoffUnmet(ctx, fl)
	albums := b.groupCutoffTracksByAlbum(tracks)
	return tracks, albums, b.resolveCutoffCount(ctx, fl, len(tracks))
}

func (b *StoreBackend) resolveCutoffCount(ctx context.Context, fl string, fallback int) int {
	if fl != "" {
		return fallback
	}
	c := b.cachedBelowCutoffCount(ctx)
	if c == 0 && fallback > 0 {
		return fallback
	}
	return c
}

func (b *StoreBackend) loadActivityWantedTab(ctx context.Context, tab, fl string) (queueItems, historyItems []WantedRow, queueCount, historyCount int, err error) {
	if b.st == nil || !b.st.HasDB() {
		allWanted, lErr := b.ListWanted(ctx, "")
		if lErr != nil {
			return nil, nil, 0, 0, lErr
		}
		queueItems, historyItems = splitActivityWantedItems(allWanted, fl)
		return queueItems, historyItems, len(queueItems), len(historyItems), nil
	}
	if qCnt, hCnt, cErr := b.st.Wanted().CountWantedActivity(ctx, fl); cErr == nil {
		queueCount = qCnt
		historyCount = hCnt
	}
	if tab != "queue" && tab != "history" {
		return nil, nil, queueCount, historyCount, nil
	}
	rows, lErr := b.st.Wanted().ListWantedActivity(ctx, tab == "history", fl, 200)
	if lErr != nil {
		return nil, nil, 0, 0, lErr
	}
	out := wantedRowsFromStore(rows)
	if tab == "history" {
		return nil, out, queueCount, historyCount, nil
	}
	b.AttachSlskdProgress(ctx, out)
	return out, nil, queueCount, historyCount, nil
}

func splitActivityWantedItems(allWanted []WantedRow, fl string) (queueItems, historyItems []WantedRow) {
	for _, item := range allWanted {
		if fl != "" &&
			!strings.Contains(strings.ToLower(item.ArtistName), fl) &&
			!strings.Contains(strings.ToLower(item.Title), fl) &&
			!strings.Contains(strings.ToLower(item.LastError), fl) &&
			!strings.Contains(strings.ToLower(string(item.Status)), fl) {
			continue
		}
		if item.Status.IsTerminal() {
			historyItems = append(historyItems, item)
		} else {
			queueItems = append(queueItems, item)
		}
	}
	return queueItems, historyItems
}

func (b *StoreBackend) loadActivityMissingItems(ctx context.Context, fl string) []MissingItemRow {
	if !b.st.HasDB() {
		return nil
	}
	now := time.Now().UTC()
	ruleCache := make(map[string]domain.MonitoringRule)
	ruleForArtist := func(mbid string) domain.MonitoringRule {
		norm := domain.NormalizeMBID(mbid)
		if r, ok := ruleCache[norm]; ok {
			return r
		}
		r := b.getArtistRule(ctx, norm)
		ruleCache[norm] = r
		return r
	}
	var missing []MissingItemRow
	seenRG := make(map[string]bool)
	if rgs, err := b.st.Artists().ListMonitoredReleaseGroupsMissingOwnedPage(ctx, fl, 0, 0); err == nil {
		for _, rg := range rgs {
			rule := ruleForArtist(rg.ArtistMBID)
			if !ShouldMonitorReleaseGroup(rule, domain.ReleaseGroup{
				MBID:             rg.MBID,
				ArtistMBID:       rg.ArtistMBID,
				Title:            rg.Title,
				PrimaryType:      rg.PrimaryType,
				SecondaryTypes:   rg.SecondaryTypes,
				FirstReleaseDate: rg.FirstReleaseDate,
			}, now) {
				continue
			}
			seenRG[rg.MBID] = true
			missing = append(missing, MissingItemRow{
				ReleaseGroupMBID: rg.MBID,
				ArtistMBID:       rg.ArtistMBID,
				ArtistName:       rg.ArtistName,
				Title:            rg.Title,
				PrimaryType:      rg.PrimaryType,
				FirstReleaseDate: rg.FirstReleaseDate,
				Reason:           "Monitored release group not in library",
			})
		}
	}
	partials, err := b.st.Artists().ListMonitoredReleaseGroupsPartialPage(ctx, fl, 0, 0)
	if err != nil {
		return missing
	}
	for _, rg := range partials {
		if seenRG[rg.ReleaseGroupMBID] {
			continue
		}
		rule := ruleForArtist(rg.ArtistMBID)
		if !ShouldMonitorReleaseGroup(rule, domain.ReleaseGroup{
			MBID:             rg.ReleaseGroupMBID,
			ArtistMBID:       rg.ArtistMBID,
			Title:            rg.Title,
			PrimaryType:      rg.PrimaryType,
			SecondaryTypes:   rg.SecondaryTypes,
			FirstReleaseDate: rg.FirstReleaseDate,
		}, now) {
			continue
		}
		seenRG[rg.ReleaseGroupMBID] = true
		missing = append(missing, MissingItemRow{
			ReleaseGroupMBID: rg.ReleaseGroupMBID,
			ReleaseMBID:      rg.ReleaseMBID,
			ArtistMBID:       rg.ArtistMBID,
			ArtistName:       rg.ArtistName,
			Title:            rg.Title,
			PrimaryType:      rg.PrimaryType,
			FirstReleaseDate: rg.FirstReleaseDate,
			OwnedTracks:      rg.OwnedTracks,
			TotalTracks:      rg.ExpectedTracks,
			Partial:          true,
			Reason:           fmt.Sprintf("Partial (%d/%d tracks)", rg.OwnedTracks, rg.ExpectedTracks),
		})
	}
	return missing
}

// LoadMBZRequestLog returns recent sanitized MusicBrainz request/cache log entries and summary counts.
func LoadMBZRequestLog(ctx context.Context, fl string) ([]MBZRequestRow, MBZRequestSummary) {
	raw := mb.RecentRequestLogs(250)
	fl = strings.ToLower(strings.TrimSpace(fl))
	filtered := make([]mb.RequestLogEntry, 0, len(raw))
	rows := make([]MBZRequestRow, 0, len(raw))
	for _, e := range raw {
		if fl != "" &&
			!strings.Contains(strings.ToLower(e.Path), fl) &&
			!strings.Contains(strings.ToLower(e.Outcome), fl) &&
			!strings.Contains(strings.ToLower(e.Error), fl) &&
			!strings.Contains(strings.ToLower(e.Method), fl) {
			continue
		}
		filtered = append(filtered, e)
		rows = append(rows, MBZRequestRow{
			Timestamp:  FormatTimeInCtx(ctx, e.Timestamp, "15:04:05"),
			Method:     e.Method,
			Path:       e.Path,
			StatusCode: e.StatusCode,
			Outcome:    e.Outcome,
			DurationMS: e.DurationMS,
			RetryAfter: e.RetryAfter,
			Error:      e.Error,
		})
	}
	s := mb.SummarizeRequestLogs(filtered)
	sum := MBZRequestSummary{
		Total:          s.Total,
		OK:             s.OK,
		Status503:      s.Status503,
		Status429:      s.Status429,
		Status404:      s.Status404,
		Errors:         s.Errors,
		CacheHits:      s.CacheHits,
		StaleFallbacks: s.StaleFallbacks,
		CacheHitRate:   s.CacheHitRate,
	}
	now := time.Now().UTC()
	for _, cs := range httpclient.OpenCircuits() {
		if cs.State == "open" && strings.Contains(strings.ToLower(cs.Host), "musicbrainz") && cs.OpenUntil.After(now) {
			sum.BreakerOpen = true
			sum.BreakerUntil = FormatTimeInCtx(ctx, cs.OpenUntil, "15:04:05")
			break
		}
	}
	return rows, sum
}

func (b *StoreBackend) loadActivityMBZSync(ctx context.Context, fl string) []MBZSyncRow {
	var rows []MBZSyncRow
	if b.st != nil && b.st.HasDB() {
		if jobs, err := b.st.Jobs().ListRecent(ctx, 50); err == nil {
			for _, j := range jobs {
				if j.Kind != "metadata_match" && j.Kind != "artist_monitor" && j.Kind != "artist_sync" && !strings.Contains(strings.ToLower(j.Kind), "mb") {
					continue
				}
				row := MBZSyncRow{
					Source:    "job",
					Kind:      j.Kind,
					Target:    fmt.Sprintf("Job #%d", j.ID),
					Status:    j.Status,
					Attempts:  j.Attempts,
					Error:     j.LastError,
					UpdatedAt: FormatTimeInCtx(ctx, j.UpdatedAt, "2006-01-02 15:04:05"),
				}
				if matchesMBZSyncFilter(row, fl) {
					rows = append(rows, row)
				}
			}
		}
	}

	b.cat.artists.Range(func(mbid string, st ArtistDetailView) bool {
		target := domain.FirstNonEmpty(st.Artist.Name, mbid)
		row := MBZSyncRow{
			Source:    "artist",
			Kind:      "artist_sync",
			Target:    target,
			DetailURL: "/artists/mbz/" + mbid,
			Status:    domain.FirstNonEmpty(st.Status, "idle"),
			Error:     st.Error,
			UpdatedAt: st.UpdatedAt,
		}
		if matchesMBZSyncFilter(row, fl) {
			rows = append(rows, row)
		}
		return true
	})
	b.cat.searches.Range(func(q string, st SearchView) bool {
		row := MBZSyncRow{
			Source:    "search",
			Kind:      "catalog_search",
			Target:    domain.FirstNonEmpty(st.Query, q),
			DetailURL: "/search?scope=unified&q=" + url.QueryEscape(domain.FirstNonEmpty(st.Query, q)),
			Status:    domain.FirstNonEmpty(st.Status, "idle"),
			Error:     st.Error,
			UpdatedAt: st.UpdatedAt,
		}
		if matchesMBZSyncFilter(row, fl) {
			rows = append(rows, row)
		}
		return true
	})

	sort.SliceStable(rows, func(i, j int) bool {
		pi, pj := mbzSyncStatusPriority(rows[i].Status), mbzSyncStatusPriority(rows[j].Status)
		if pi != pj {
			return pi < pj
		}
		return rows[i].UpdatedAt > rows[j].UpdatedAt
	})
	if len(rows) > 100 {
		rows = rows[:100]
	}
	return rows
}

func matchesMBZSyncFilter(r MBZSyncRow, fl string) bool {
	if fl == "" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Kind), fl) ||
		strings.Contains(strings.ToLower(r.Target), fl) ||
		strings.Contains(strings.ToLower(r.Status), fl) ||
		strings.Contains(strings.ToLower(r.Error), fl)
}

func mbzSyncStatusPriority(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "loading", "leased", "claimed":
		return 0
	case "pending", "queued":
		return 1
	case "error", "failed", "not_found":
		return 2
	default:
		return 3
	}
}

func (b *StoreBackend) loadActivityCutoffUnmet(ctx context.Context, fl string) []LibraryTrackRow {
	var tracks []LibraryTrackRow
	if snap := b.peekLibrarySnapshot(); snap != nil {
		tracks = snap.allTracks
	} else if b.st != nil && b.st.HasDB() {
		b.mu.RLock()
		defRule := b.defaultRule
		b.mu.RUnlock()
		prof := QualityProfileForRule(defRule)
		excludeLossless := MeetsQualityCutoff(judge.TierFLACHiRes, prof) &&
			MeetsQualityCutoff(judge.TierFLACStandard, prof) &&
			MeetsQualityCutoff(judge.TierOtherLossless, prof)
		qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
		defer cancel()
		if dbRows, err := b.st.Tracks().ListTracksCandidateCutoffPage(qCtx, fl, excludeLossless, 0, 0); err == nil {
			tracks = mapStoreTracksToWeb(ctx, dbRows, prof)
		}
	}
	var cutoffUnmet []LibraryTrackRow
	for _, tr := range tracks {
		if !tr.NeedsUpgrade {
			continue
		}
		if fl != "" && !strings.Contains(strings.ToLower(tr.Title), fl) && !strings.Contains(strings.ToLower(tr.ArtistCredit), fl) && !strings.Contains(strings.ToLower(domain.FirstNonEmpty(tr.AlbumTitle, tr.TrackRow.AlbumTitle)), fl) {
			continue
		}
		cutoffUnmet = append(cutoffUnmet, tr)
	}
	return cutoffUnmet
}

// GetCutoffTracksPage returns one paginated page of Cutoff Unmet tracks.
func (b *StoreBackend) GetCutoffTracksPage(ctx context.Context, filter string, page, limit int) ([]LibraryTrackRow, int, error) {
	fl := strings.ToLower(strings.TrimSpace(filter))
	if limit <= 0 {
		limit = 50
	}
	if page <= 0 {
		page = 1
	}
	offset := (page - 1) * limit
	if b.st == nil || !b.st.HasDB() || b.peekLibrarySnapshot() != nil {
		all := b.loadActivityCutoffUnmet(ctx, fl)
		if offset >= len(all) {
			return nil, len(all), nil
		}
		end := min(offset+limit, len(all))
		return all[offset:end], len(all), nil
	}
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	excludeLossless := MeetsQualityCutoff(judge.TierFLACHiRes, prof) &&
		MeetsQualityCutoff(judge.TierFLACStandard, prof) &&
		MeetsQualityCutoff(judge.TierOtherLossless, prof)
	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _, totalTracks, err := b.st.Tracks().ListCutoffAlbumGroupsPage(qCtx, fl, excludeLossless, 1, 0)
	if err != nil {
		return nil, 0, err
	}
	dbRows, err := b.st.Tracks().ListTracksCandidateCutoffPage(qCtx, fl, excludeLossless, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	tracks := mapStoreTracksToWeb(ctx, dbRows, prof)
	out := make([]LibraryTrackRow, 0, len(tracks))
	for _, tr := range tracks {
		if tr.NeedsUpgrade {
			out = append(out, tr)
		}
	}
	return out, totalTracks, nil
}

// GetCutoffAlbumsPage returns one SQL-paginated page of Cutoff Unmet album groups.
func (b *StoreBackend) GetCutoffAlbumsPage(ctx context.Context, filter string, page, limit int) ([]CutoffAlbumGroup, int, int, error) {
	fl := strings.ToLower(strings.TrimSpace(filter))
	if limit <= 0 {
		limit = 50
	}
	if page <= 0 {
		page = 1
	}
	offset := (page - 1) * limit
	if b.st == nil || !b.st.HasDB() {
		all := b.groupCutoffTracksByAlbum(b.loadActivityCutoffUnmet(ctx, fl))
		totalAlbums := len(all)
		totalTracks := 0
		for _, g := range all {
			totalTracks += g.TrackCount
		}
		if offset >= len(all) {
			return nil, totalAlbums, totalTracks, nil
		}
		end := min(offset+limit, len(all))
		return all[offset:end], totalAlbums, totalTracks, nil
	}

	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	excludeLossless := MeetsQualityCutoff(judge.TierFLACHiRes, prof) &&
		MeetsQualityCutoff(judge.TierFLACStandard, prof) &&
		MeetsQualityCutoff(judge.TierOtherLossless, prof)

	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	sqlGroups, totalAlbums, totalTracks, err := b.st.Tracks().ListCutoffAlbumGroupsPage(qCtx, fl, excludeLossless, limit, offset)
	if err != nil {
		return nil, 0, 0, err
	}
	if len(sqlGroups) == 0 {
		return nil, totalAlbums, totalTracks, nil
	}

	// Fetch track metadata only for the album groups on the current page.
	var pageTrackIDs []int64
	for _, g := range sqlGroups {
		pageTrackIDs = append(pageTrackIDs, g.TrackIDs...)
	}
	byID := make(map[int64]LibraryTrackRow, len(pageTrackIDs))
	if dbTracks, tErr := b.st.Tracks().ListTracksByIDs(qCtx, pageTrackIDs); tErr == nil {
		for _, tr := range mapStoreTracksToWeb(ctx, dbTracks, prof) {
			byID[tr.ID] = tr
		}
	}

	groups := make([]CutoffAlbumGroup, 0, len(sqlGroups))
	for _, sg := range sqlGroups {
		var tracks []LibraryTrackRow
		var ids []int64
		lowestRank := -1
		lowestQuality := "Unknown"
		for _, tid := range sg.TrackIDs {
			tr, ok := byID[tid]
			if !ok {
				continue
			}
			// Filter out tracks that actually meet cutoff (e.g. mixed lossy/lossless albums when not excluded in SQL).
			if !tr.NeedsUpgrade {
				continue
			}
			tracks = append(tracks, tr)
			ids = append(ids, tid)
			tier := cutoffTrackTier(tr)
			rank := cutoffTierRank(tier, prof)
			qLabel := domain.FirstNonEmpty(tr.QualityLabel, string(tier), "Unknown")
			if rank > lowestRank {
				lowestRank = rank
				lowestQuality = qLabel
			}
		}
		if len(tracks) == 0 {
			continue
		}
		detailURL := ""
		if sg.FirstTrackID > 0 {
			detailURL = localAlbumURL(sg.FirstTrackID)
		} else if sg.ReleaseMBID != "" {
			detailURL = CanonicalAlbumURL("", sg.ReleaseMBID, 0)
		}
		groups = append(groups, CutoffAlbumGroup{
			Key:              sg.AlbumKey,
			ArtistName:       sg.ArtistName,
			AlbumTitle:       sg.AlbumTitle,
			ReleaseMBID:      domain.NormalizeMBID(sg.ReleaseMBID),
			ReleaseGroupMBID: domain.NormalizeMBID(sg.ReleaseGroupMBID),
			FirstTrackID:     sg.FirstTrackID,
			DetailURL:        detailURL,
			TrackCount:       len(tracks),
			LowestQuality:    lowestQuality,
			LowestRank:       lowestRank,
			Tracks:           tracks,
			TrackIDs:         ids,
		})
	}
	return groups, totalAlbums, totalTracks, nil
}

func cutoffTrackTier(tr LibraryTrackRow) judge.QualityTier {
	label := strings.TrimSpace(tr.QualityLabel)
	if label != "" {
		if t := judge.QualityTier(label); defaultTierOrderRank(t) != int(^uint(0)>>1) {
			return t
		}
		if t := judge.ClassifyAdvertisedQuality(label, 0, 0, 0); t != judge.TierUnknown {
			return t
		}
	}
	return judge.ClassifyAdvertisedQuality(tr.Path, 0, 0, 0)
}

func cutoffTierRank(tier judge.QualityTier, prof judge.QualityProfile) int {
	rank := judge.RankTier(tier, prof)
	if rank == int(^uint(0)>>1) {
		return defaultTierOrderRank(tier)
	}
	return rank
}

func (b *StoreBackend) groupCutoffTracksByAlbum(tracks []LibraryTrackRow) []CutoffAlbumGroup {
	if len(tracks) == 0 {
		return nil
	}
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)

	byKey := make(map[string]int, len(tracks))
	groups := make([]CutoffAlbumGroup, 0, len(tracks))
	for _, tr := range tracks {
		relMBID := domain.NormalizeMBID(tr.ReleaseMBID)
		artist := domain.FirstNonEmpty(tr.AlbumArtist, tr.ArtistCredit, "Unknown Artist")
		album := domain.FirstNonEmpty(tr.AlbumTitle, tr.TrackRow.AlbumTitle, "Unknown Album")
		key := relMBID
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(artist)) + "||" + strings.ToLower(strings.TrimSpace(album))
		}
		tier := cutoffTrackTier(tr)
		rank := cutoffTierRank(tier, prof)
		qLabel := domain.FirstNonEmpty(tr.QualityLabel, string(tier), "Unknown")

		idx, exists := byKey[key]
		if !exists {
			detailURL := ""
			if tr.ID > 0 {
				detailURL = localAlbumURL(tr.ID)
			} else if relMBID != "" {
				detailURL = CanonicalAlbumURL("", relMBID, 0)
			}
			groups = append(groups, CutoffAlbumGroup{
				Key:              key,
				ArtistName:       artist,
				ArtistMBID:       domain.NormalizeMBID(tr.ArtistMBID),
				AlbumTitle:       album,
				ReleaseMBID:      relMBID,
				ReleaseGroupMBID: domain.NormalizeMBID(tr.ReleaseGroupMBID),
				FirstTrackID:     tr.ID,
				DetailURL:        detailURL,
				TrackCount:       1,
				LowestQuality:    qLabel,
				LowestRank:       rank,
				Tracks:           []LibraryTrackRow{tr},
				TrackIDs:         []int64{tr.ID},
			})
			byKey[key] = len(groups) - 1
			continue
		}
		g := &groups[idx]
		g.TrackCount++
		g.Tracks = append(g.Tracks, tr)
		g.TrackIDs = append(g.TrackIDs, tr.ID)
		if rank > g.LowestRank {
			g.LowestRank = rank
			g.LowestQuality = qLabel
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].TrackCount != groups[j].TrackCount {
			return groups[i].TrackCount > groups[j].TrackCount
		}
		if c := cmpFold(groups[i].ArtistName, groups[j].ArtistName); c != 0 {
			return c < 0
		}
		return cmpFold(groups[i].AlbumTitle, groups[j].AlbumTitle) < 0
	})
	return groups
}

// GetDuplicatesView implements GetDuplicatesView.
func (b *StoreBackend) GetDuplicatesView(ctx context.Context) (DuplicatesView, error) {
	b.diag.mu.RLock()
	libScanning := b.diag.scanRunning
	hasCached := b.diag.dup.valid
	running := b.diag.dupRunning
	scanStage := b.diag.scanStage
	scanDone := b.diag.scanDone
	scanTotal := b.diag.scanTotal
	groups := append([]scanner.DuplicateGroup(nil), b.diag.dup.val.groups...)
	crossGroups := append([]scanner.DuplicateGroup(nil), b.diag.dup.val.cross...)
	lastAt := b.diag.dup.cachedAt
	lastErr := b.diag.dupLastErr
	b.diag.mu.RUnlock()

	if !hasCached && !running && !libScanning && b.scanner != nil {
		_ = b.TriggerDuplicatesRescan(ctx)
		running = true
		if scanStage == "" {
			scanStage = "scanning"
		}
	}

	pct := 0
	if scanTotal > 0 {
		pct = scanDone * 100 / scanTotal
		if pct > 100 {
			pct = 100
		}
	}
	view := DuplicatesView{
		Groups:             groups,
		CrossReleaseGroups: crossGroups,
		Scanning:           running || libScanning,
		HasCached:          hasCached,
		ScanPhase:          scanStage,
		ScanProcessed:      scanDone,
		ScanTotal:          scanTotal,
		ScanPercent:        pct,
		LastError:          lastErr,
	}
	if !lastAt.IsZero() {
		view.LastScanAt = FormatTimeInCtx(ctx, lastAt, "2006-01-02 15:04:05 MST")
	}
	return view, nil
}

// TriggerDuplicatesRescan implements TriggerDuplicatesRescan.
func (b *StoreBackend) TriggerDuplicatesRescan(ctx context.Context) error {
	if b.scanner == nil {
		return nil
	}
	b.diag.mu.Lock()
	if b.diag.scanRunning || b.diag.dupRunning {
		b.diag.mu.Unlock()
		return nil
	}
	b.diag.dupRunning = true
	b.diag.dupLastErr = ""
	b.diag.mu.Unlock()

	b.goTracked(ctx, func(bgCtx context.Context) {
		defer func() {
			b.diag.mu.Lock()
			b.diag.dupRunning = false
			b.diag.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(bgCtx, 5*time.Minute)
		defer cancel()
		b.prepareScanSnapshots(ctx, false)
		res, err := b.scanner.Scan(ctx)
		b.diag.mu.Lock()
		if err != nil {
			b.diag.dupLastErr = err.Error()
		} else {
			b.diag.dup.set(dupSnapshot{
				groups: append([]scanner.DuplicateGroup(nil), res.Duplicates...),
				cross:  append([]scanner.DuplicateGroup(nil), res.CrossReleaseDuplicates...),
			}, time.Now())
		}
		b.diag.mu.Unlock()
	})
	return nil
}

// SyncSubsonicStarred implements SyncSubsonicStarred.
func (b *StoreBackend) SyncSubsonicStarred(ctx context.Context) (int, error) {
	if !b.st.HasDB() {
		return 0, nil
	}
	dc := b.loadDownloaderConfig(ctx)
	if strings.TrimSpace(dc.SubsonicURL) == "" {
		return 0, fmt.Errorf("OpenSubsonic URL is not configured")
	}
	client := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	return b.syncStarredFromClient(ctx, client)
}

func (b *StoreBackend) syncStarredFromClient(ctx context.Context, client *subsonic.Client) (int, error) {
	res, err := client.GetStarred2(ctx)
	if err != nil {
		return 0, err
	}
	if len(res.Songs) == 0 {
		if err := b.st.Tracks().ReplaceStarredTracks(ctx, nil); err != nil {
			return 0, err
		}
		return 0, nil
	}
	pathSet := make(map[string]bool, len(res.Songs))
	baseSet := make(map[string]bool, len(res.Songs))
	pairSet := make(map[string]bool, len(res.Songs))
	for _, s := range res.Songs {
		if p := strings.ToLower(strings.TrimSpace(s.Path)); p != "" {
			pathSet[p] = true
			baseSet[strings.ToLower(filepath.Base(p))] = true
		}
		k := strings.ToLower(strings.TrimSpace(s.Artist)) + "|" + strings.ToLower(strings.TrimSpace(s.Title))
		if k != "|" {
			pairSet[k] = true
		}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	basenames := make([]string, 0, len(baseSet))
	for bn := range baseSet {
		basenames = append(basenames, bn)
	}
	pairs := make([]string, 0, len(pairSet))
	for pair := range pairSet {
		pairs = append(pairs, pair)
	}
	starredIDs, err := b.st.Tracks().MatchStarredTrackIDs(ctx, paths, basenames, pairs)
	if err != nil {
		return 0, err
	}
	if err := b.st.Tracks().ReplaceStarredTracks(ctx, starredIDs); err != nil {
		return 0, err
	}
	return len(starredIDs), nil
}
