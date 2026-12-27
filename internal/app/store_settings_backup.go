package app

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// SaveDailyBackupConfig persists the automated daily backup configuration.
func (b *StoreBackend) SaveDailyBackupConfig(ctx context.Context, cfg worker.DailyBackupConfig) error {
	if cfg.RetainCount <= 0 {
		cfg.RetainCount = 7
	}
	b.invalidateSettingsCache()
	if err := stateSet(ctx, b, "daily_backup_config", cfg); err != nil {
		return err
	}
	b.recordAudit(ctx, "settings_update", "daily_backup", fmt.Sprintf("enabled=%t retain=%d", cfg.Enabled, cfg.RetainCount))
	log.Printf("settings updated: daily_backup enabled=%t retain=%d (actor=%s)", cfg.Enabled, cfg.RetainCount, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

// ExportBackup implements ExportBackup.
func (b *StoreBackend) ExportBackup(ctx context.Context) (BackupSnapshot, error) {
	artists, err := b.ListArtists(ctx)
	if err != nil {
		return BackupSnapshot{}, err
	}
	wanted, err := b.listAllWantedForBackup(ctx)
	if err != nil {
		return BackupSnapshot{}, err
	}
	paused, _ := b.IsQueuePaused(ctx)
	sv, _ := b.GetSettings(ctx)
	dirs := sv.Directories
	if dirs.ReadOnlyRoots == nil {
		dirs.ReadOnlyRoots = []string{}
	} else {
		dirs.ReadOnlyRoots = append([]string(nil), dirs.ReadOnlyRoots...)
	}
	var dirsPtr *DirectoryConfig
	if strings.TrimSpace(dirs.MusicRoot) != "" || strings.TrimSpace(dirs.StagingRoot) != "" {
		dirsCopy := dirs
		dirsPtr = &dirsCopy
	}
	sleepCfg := sv.SleepConfig
	hygCfg := sv.HygieneConfig
	relPrefs := sv.ReleasePrefs
	upgPol := sv.UpgradePolicy
	lyrCfg := sv.LyricsConfig
	covCfg := sv.CoverArt
	dailyCfg := sv.DailyBackup
	return BackupSnapshot{
		Version:       1,
		ExportedAt:    time.Now().UTC().Format(time.RFC3339),
		Artists:       artists,
		Wanted:        wanted,
		PathRules:     sv.PathRules,
		DefaultRule:   sv.DefaultRule,
		Presets:       sv.MonitoringPresets,
		QueuePaused:   paused,
		Directories:   dirsPtr,
		SleepConfig:   &sleepCfg,
		HygieneConfig: &hygCfg,
		ReleasePrefs:  &relPrefs,
		UpgradePolicy: &upgPol,
		LyricsConfig:  &lyrCfg,
		CoverArt:      &covCfg,
		DailyBackup:   &dailyCfg,
		ImportLists:   append([]ImportListRow(nil), sv.ImportLists...),
	}, nil
}

func (b *StoreBackend) listAllWantedForBackup(ctx context.Context) ([]WantedRow, error) {
	if b.st == nil || !b.st.HasDB() {
		return b.ListWanted(ctx, "")
	}
	rows, err := b.st.Wanted().ListAllWanted(ctx)
	if err != nil {
		return nil, err
	}
	out := wantedRowsFromStore(rows)
	b.AttachSlskdProgress(ctx, out)
	return out, nil
}

func importBackupData(ctx context.Context, runB *StoreBackend, snap BackupSnapshot) error {
	if err := runB.importBackupSettings(ctx, snap); err != nil {
		return err
	}
	if err := runB.SetQueuePaused(ctx, snap.QueuePaused); err != nil {
		return err
	}
	presetIDByName, presetIDByOldID, err := runB.importBackupPresets(ctx, snap.Presets)
	if err != nil {
		return err
	}
	for _, a := range snap.Artists {
		if !domain.IsValidMBID(a.MBID) || a.Name == "" {
			continue
		}
		asgn := assignmentForBackupArtist(a, presetIDByName, presetIDByOldID)
		if err := runB.AddArtist(ctx, a.MBID, a.Name, asgn); err != nil {
			return err
		}
		if !a.Monitored && runB.st != nil && runB.st.HasDB() {
			if err := runB.st.Artists().SetArtistMonitored(ctx, a.MBID, false); err != nil {
				return err
			}
		}
	}
	for _, w := range snap.Wanted {
		if err := runB.restoreWantedRow(ctx, w); err != nil {
			return err
		}
	}
	return nil
}

// ImportBackup implements ImportBackup.
func (b *StoreBackend) ImportBackup(ctx context.Context, snap BackupSnapshot) error {
	if b.st == nil || !b.st.HasDB() {
		return importBackupData(ctx, b, snap)
	}

	// Run all DB mutations inside a single transaction using a tx-scoped backend
	// so in-memory caches/hooks on b are only updated after commit.
	var txBackend *StoreBackend
	if err := b.st.InTx(ctx, "import backup tx", func(txSt *store.Store) error {
		txBackend = NewStoreBackend(ctx, txSt, nil, nil, b.guard)
		defer func() {
			if txBackend.bgCancel != nil {
				txBackend.bgCancel()
			}
		}()
		b.mu.RLock()
		txBackend.secretKey = b.secretKey
		txBackend.pathRules = b.pathRules
		txBackend.defaultRule = b.defaultRule
		txBackend.hygiene = b.hygiene
		txBackend.releasePrefs = b.releasePrefs
		txBackend.directoryCfg = b.directoryCfg
		b.mu.RUnlock()
		if b.scheduler != nil {
			txBackend.scheduler = worker.NewUsageScheduler(b.scheduler.Config(), time.Now())
		}
		return importBackupData(ctx, txBackend, snap)
	}); err != nil {
		return err
	}

	// Commit succeeded: apply in-memory config/cache updates on b.
	if txBackend != nil {
		b.mu.Lock()
		for k, v := range txBackend.artistAssignments {
			b.artistAssignments[k] = v
		}
		b.mu.Unlock()
	}
	if err := b.importBackupSettingsInMemory(ctx, snap); err != nil {
		return err
	}
	b.invalidateSettingsCache()
	b.InvalidateCatalogCaches()
	detail := fmt.Sprintf("artists=%d wanted=%d", len(snap.Artists), len(snap.Wanted))
	b.recordAudit(ctx, "backup_import", "system", detail)
	log.Printf("backup imported: %s (actor=%s)", detail, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

func (b *StoreBackend) importBackupSettingsInMemory(ctx context.Context, snap BackupSnapshot) error {
	b.mu.Lock()
	if snap.PathRules.StandardTemplate != "" || snap.PathRules.CompilationTemplate != "" || snap.PathRules.SingleTemplate != "" {
		b.pathRules = snap.PathRules
	}
	if snap.DefaultRule.Scope != "" {
		b.defaultRule = snap.DefaultRule
	}
	if snap.HygieneConfig != nil {
		b.hygiene = *snap.HygieneConfig
	}
	if snap.ReleasePrefs != nil {
		b.releasePrefs = *snap.ReleasePrefs
	}
	if snap.CoverArt != nil {
		b.coverArtCfg = *snap.CoverArt
	}
	b.mu.Unlock()
	if snap.SleepConfig != nil && b.scheduler != nil {
		b.scheduler.UpdateConfig(*snap.SleepConfig)
	}
	if err := b.SetQueuePaused(ctx, snap.QueuePaused); err != nil {
		return err
	}
	if snap.Directories != nil && (strings.TrimSpace(snap.Directories.MusicRoot) != "" || strings.TrimSpace(snap.Directories.StagingRoot) != "") {
		dirs := *snap.Directories
		if dirs.ReadOnlyRoots == nil {
			dirs.ReadOnlyRoots = []string{}
		}
		if err := ValidateDirectoryConfig(dirs); err == nil {
			b.SetDirectoryConfig(dirs)
		} else {
			log.Printf("WARN backup import skipped invalid directories: %v", err)
		}
	}
	_ = ctx
	return nil
}

func (b *StoreBackend) importBackupPresets(ctx context.Context, presets []domain.MonitoringPreset) (map[string]int64, map[int64]int64, error) {
	byName := make(map[string]int64, len(presets))
	byOldID := make(map[int64]int64, len(presets))
	for _, p := range presets {
		if strings.TrimSpace(p.Name) == "" {
			continue
		}
		oldID := p.ID
		p.ID = 0 // upsert by unique name on import
		saved, err := b.SaveMonitoringPreset(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		byName[strings.ToLower(strings.TrimSpace(saved.Name))] = saved.ID
		if oldID > 0 {
			byOldID[oldID] = saved.ID
		}
	}
	if existing, err := b.ListMonitoringPresets(ctx); err == nil {
		for _, p := range existing {
			key := strings.ToLower(strings.TrimSpace(p.Name))
			if _, ok := byName[key]; !ok {
				byName[key] = p.ID
			}
		}
	}
	return byName, byOldID, nil
}

func assignmentForBackupArtist(a ArtistRow, byName map[string]int64, byOldID map[int64]int64) domain.ArtistRuleAssignment {
	switch domain.RuleMode(strings.ToLower(strings.TrimSpace(a.RuleMode))) {
	case domain.RuleModeDefault:
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModePreset:
		pid := byName[strings.ToLower(strings.TrimSpace(a.RulePresetName))]
		if pid == 0 && a.RulePresetID > 0 {
			pid = byOldID[a.RulePresetID]
		}
		if pid > 0 {
			return domain.ArtistRuleAssignment{
				Mode:       domain.RuleModePreset,
				PresetID:   pid,
				PresetName: a.RulePresetName,
			}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModeCustom:
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: a.Rule}
	default:
		if strings.TrimSpace(string(a.Rule.Scope)) != "" {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: a.Rule}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	}
}

func (b *StoreBackend) importBackupSettings(ctx context.Context, snap BackupSnapshot) error {
	if snap.PathRules.StandardTemplate != "" || snap.PathRules.CompilationTemplate != "" || snap.PathRules.SingleTemplate != "" {
		if err := b.SavePathRules(ctx, snap.PathRules, snap.DefaultRule); err != nil {
			return err
		}
	} else if snap.DefaultRule.Scope != "" {
		b.mu.RLock()
		rules := b.pathRules
		b.mu.RUnlock()
		if err := b.SavePathRules(ctx, rules, snap.DefaultRule); err != nil {
			return err
		}
	}
	if snap.Directories != nil && (strings.TrimSpace(snap.Directories.MusicRoot) != "" || strings.TrimSpace(snap.Directories.StagingRoot) != "") {
		dirs := *snap.Directories
		if dirs.ReadOnlyRoots == nil {
			dirs.ReadOnlyRoots = []string{}
		}
		if err := b.SaveDirectoryConfig(ctx, dirs); err != nil {
			return err
		}
	}
	if snap.SleepConfig != nil || snap.HygieneConfig != nil || snap.ReleasePrefs != nil {
		if err := b.importBackupExtendedSettings(ctx, snap); err != nil {
			return err
		}
	}
	if snap.UpgradePolicy != nil {
		if err := b.SaveUpgradePolicy(ctx, *snap.UpgradePolicy); err != nil {
			return err
		}
	}
	if snap.LyricsConfig != nil {
		if err := b.SaveLyricsConfig(ctx, *snap.LyricsConfig); err != nil {
			return err
		}
	}
	if snap.CoverArt != nil {
		if err := b.SaveCoverArtConfig(ctx, *snap.CoverArt); err != nil {
			return err
		}
	}
	if snap.DailyBackup != nil {
		if err := b.SaveDailyBackupConfig(ctx, *snap.DailyBackup); err != nil {
			return err
		}
	}
	if len(snap.ImportLists) > 0 && b.st != nil && b.st.HasDB() {
		return b.importBackupImportLists(ctx, snap.ImportLists)
	}
	return nil
}

func (b *StoreBackend) importBackupExtendedSettings(ctx context.Context, snap BackupSnapshot) error {
	sv, _ := b.GetSettings(ctx)
	sleepCfg := sv.SleepConfig
	if snap.SleepConfig != nil {
		sleepCfg = *snap.SleepConfig
	}
	hygCfg := sv.HygieneConfig
	if snap.HygieneConfig != nil {
		hygCfg = *snap.HygieneConfig
	}
	relPrefs := sv.ReleasePrefs
	if snap.ReleasePrefs != nil {
		relPrefs = *snap.ReleasePrefs
	}
	return b.SaveExtendedSettings(ctx, sleepCfg, hygCfg, relPrefs)
}

func (b *StoreBackend) importBackupImportLists(ctx context.Context, lists []ImportListRow) error {
	existing, _ := b.ListImportLists(ctx)
	seen := make(map[string]bool, len(existing))
	for _, ex := range existing {
		seen[strings.ToLower(strings.TrimSpace(ex.Kind))+"\x00"+strings.TrimSpace(ex.Source)] = true
	}
	for _, il := range lists {
		key := strings.ToLower(strings.TrimSpace(il.Kind)) + "\x00" + strings.TrimSpace(il.Source)
		if strings.TrimSpace(il.Source) == "" || seen[key] {
			continue
		}
		if err := b.AddImportList(ctx, il.Name, il.Kind, il.Source); err != nil {
			return err
		}
		seen[key] = true
	}
	return nil
}

func (b *StoreBackend) restoreWantedRow(ctx context.Context, w WantedRow) error {
	title := strings.TrimSpace(w.Title)
	artist := strings.TrimSpace(w.ArtistName)
	if title == "" || artist == "" {
		return nil
	}
	kind := domain.WantedKind(strings.ToLower(strings.TrimSpace(string(w.Kind))))
	if kind != domain.WantedKindRelease && kind != domain.WantedKindReleaseGroup && kind != domain.WantedKindRecording {
		return nil
	}
	if !w.Status.IsTerminal() {
		_, err := b.AddWanted(ctx, kind, domain.NormalizeMBID(w.ActiveMBID()), artist, title)
		return err
	}
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	ins := store.WantedInsert{
		Kind:        string(kind),
		ArtistName:  artist,
		Title:       title,
		Status:      string(w.Status),
		RequestedBy: domain.ActorFromContext(ctx),
	}
	if kind == domain.WantedKindRelease && domain.IsValidMBID(w.ReleaseMBID) {
		b.ensureReleaseRow(ctx, w.ReleaseMBID, "", title, artist)
		ins.ReleaseMBID = domain.NormalizeMBID(w.ReleaseMBID)
	}
	if kind == domain.WantedKindReleaseGroup {
		if domain.IsValidMBID(w.ReleaseGroupMBID) {
			ins.ReleaseGroupMBID = domain.NormalizeMBID(w.ReleaseGroupMBID)
		}
		if domain.IsValidMBID(w.ReleaseMBID) {
			b.ensureReleaseRow(ctx, w.ReleaseMBID, ins.ReleaseGroupMBID, title, artist)
			ins.ReleaseMBID = domain.NormalizeMBID(w.ReleaseMBID)
		}
	}
	if kind == domain.WantedKindRecording && domain.IsValidMBID(w.RecordingMBID) {
		ins.RecordingMBID = domain.NormalizeMBID(w.RecordingMBID)
	}
	wid, err := b.st.Wanted().InsertWanted(ctx, ins)
	if err != nil {
		return err
	}
	if w.LastError != "" && w.Status != domain.WantedStatusImported {
		_ = b.st.Wanted().UpdateWantedStatus(ctx, wid, domain.WantedStatus(w.Status), w.LastError)
	}
	return nil
}

// GetStats implements GetStats.
func (b *StoreBackend) GetStats(ctx context.Context, smartView string) (StatsView, error) {
	view, _, err := b.GetStatsPaged(ctx, smartView, 1, 500)
	return view, err
}

// GetStatsPaged returns library statistics and a SQL-paginated smart-view track slice.
func (b *StoreBackend) GetStatsPaged(ctx context.Context, smartView string, page, limit int) (StatsView, int, error) {
	var artists, rgs, rels int
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	if b.st == nil || !b.st.HasDB() {
		return StatsView{
			Stats:     worker.AggregateLibraryStats(artists, rgs, rels, nil, 0),
			SmartView: smartView,
		}, 0, nil
	}
	const statsCacheTTL = 60 * time.Second
	seq := b.currentLibrarySeq()
	b.lib.mu.RLock()
	cachedView, cacheWarm := b.lib.stats.getWithSeq(statsCacheTTL, seq, time.Now())
	b.lib.mu.RUnlock()

	if smartView == "" && cacheWarm {
		return cachedView, 0, nil
	}
	qCtx, qCancel := store.WithStatementTimeout(ctx, 10*time.Second)
	defer qCancel()

	var view StatsView
	if cacheWarm {
		view = cachedView
		view.Tracks = nil
	} else {
		var ok bool
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			artists, rgs, rels, _ = b.st.Artists().CountCatalogEntities(qCtx)
		}()
		go func() {
			defer wg.Done()
			view, ok = b.getStatsSummaryView(qCtx, 0, 0, 0, prof)
		}()
		wg.Wait()
		if !ok {
			view = StatsView{
				Stats: worker.AggregateLibraryStats(artists, rgs, rels, nil, 0),
			}
		} else {
			view.Stats.Artists = artists
			view.Stats.ReleaseGroups = rgs
			view.Stats.Releases = rels
		}
		b.lib.mu.Lock()
		b.lib.stats.setWithSeq(view, seq, time.Now())
		b.lib.mu.Unlock()
	}
	view.SmartView = smartView
	if smartView == "" {
		return view, len(view.Tracks), nil
	}
	if page < 1 {
		page = 1
	}
	if limit <= 0 {
		limit = 50
	}
	excludeLossless := MeetsQualityCutoff(judge.TierFLACStandard, prof) && MeetsQualityCutoff(judge.TierOtherLossless, prof)
	smartKey := fmt.Sprintf("%s:%t", smartView, excludeLossless)
	b.lib.mu.RLock()
	total, hasTotal := b.lib.smartCounts[smartKey]
	if b.lib.stats.seq != seq {
		hasTotal = false
	}
	b.lib.mu.RUnlock()
	if !hasTotal {
		var err error
		total, err = b.st.Tracks().CountSmartViewTracks(qCtx, smartView, excludeLossless)
		if err != nil {
			return view, 0, err
		}
		b.lib.mu.Lock()
		if b.lib.smartCounts == nil || b.lib.stats.seq != seq {
			b.lib.smartCounts = make(map[string]int)
		}
		b.lib.smartCounts[smartKey] = total
		b.lib.mu.Unlock()
	}
	offset := (page - 1) * limit
	dbRows, err := b.st.Tracks().ListSmartViewTracks(qCtx, smartView, excludeLossless, limit, offset)
	if err != nil {
		return view, 0, err
	}
	rowsOut := make([]TrackRow, 0, len(dbRows))
	for _, r := range dbRows {
		tr := mapStoreTrackToWebTrackRow(r, prof)
		if smartView == "below_cutoff" && !tr.NeedsUpgrade {
			continue
		}
		rowsOut = append(rowsOut, tr)
	}
	view.Tracks = rowsOut
	return view, total, nil
}

func (b *StoreBackend) getStatsSummaryView(ctx context.Context, artists, rgs, rels int, prof judge.QualityProfile) (StatsView, bool) {
	sum, sErr := b.st.Tracks().GetStatsSummary(ctx)
	if sErr != nil || sum.TotalTracks <= 0 {
		return StatsView{}, false
	}
	if artists == 0 && sum.TotalArtists > 0 {
		artists = sum.TotalArtists
	}
	var (
		formats    map[string]int
		genres     map[string]int
		qRows      []store.QualityCountRow
		qErr       error
		rootCounts map[string]int
		recent     []store.LibraryTrackRow
		wg         sync.WaitGroup
	)
	var allRoots []string
	if b.guard != nil {
		wRoots, rRoots := b.guard.Roots()
		allRoots = append(append(allRoots, wRoots...), rRoots...)
	}
	wg.Add(5)
	go func() {
		defer wg.Done()
		formats, _ = b.st.Tracks().ListFormatCounts(ctx)
	}()
	go func() {
		defer wg.Done()
		genres, _ = b.st.Tracks().ListGenreCounts(ctx)
	}()
	go func() {
		defer wg.Done()
		qRows, qErr = b.st.Tracks().ListQualityCounts(ctx)
	}()
	go func() {
		defer wg.Done()
		rootCounts, _ = b.st.Tracks().ListRootCounts(ctx, allRoots)
	}()
	go func() {
		defer wg.Done()
		recent, _ = b.st.Tracks().ListRecentTracks(ctx, 50)
	}()
	wg.Wait()

	tierCounts := make(map[string]int)
	if qErr == nil {
		for _, qr := range qRows {
			fakePath := "track"
			if qr.Format != "" {
				fakePath += "." + qr.Format
			}
			tier := judge.ClassifyAdvertisedQuality(fakePath, qr.BitrateKbps, qr.BitDepth, qr.SampleRate)
			tierCounts[string(tier)] += qr.Count
		}
	}
	rowsOut := make([]TrackRow, 0, len(recent))
	for _, r := range recent {
		rowsOut = append(rowsOut, mapStoreTrackToWebTrackRow(r, prof))
	}
	return StatsView{
		Stats: worker.LibraryStats{
			Artists:         artists,
			ReleaseGroups:   rgs,
			Releases:        rels,
			Tracks:          sum.TotalTracks,
			TotalBytes:      sum.TotalBytes,
			TotalDurationMS: sum.TotalDuration,
			ByFormat:        mapCountsToBuckets(formats, 20),
			ByTier:          mapCountsToBuckets(tierCounts, 20),
			ByRoot:          mapCountsToBuckets(rootCounts, 20),
			TopGenres:       mapCountsToBuckets(genres, 20),
		},
		Tracks: rowsOut,
	}, true
}

func mapStoreTrackToWebTrackRow(r store.LibraryTrackRow, prof judge.QualityProfile) TrackRow {
	tr := TrackRow{
		ID:               r.ID,
		Path:             r.Path,
		RecordingMBID:    r.RecordingMBID,
		ReleaseMBID:      r.ReleaseMBID,
		ArtistCredit:     r.ArtistCredit,
		AlbumTitle:       r.AlbumTitle,
		Title:            r.TrackTitle,
		DiscNumber:       r.DiscNumber,
		TrackNumber:      r.TrackNumber,
		DurationMS:       r.DurationMS,
		ReadOnly:         r.ReadOnly,
		IgnoreCutoff:     r.IgnoreCutoff,
		IgnoreMBMatching: r.IgnoreMBMatching,
		Owned:            true,
	}
	tier := judge.ClassifyAdvertisedQuality(tr.Path, r.BitrateKbps, r.BitDepth, r.SampleRate)
	tr.QualityLabel = string(tier)
	tr.NeedsUpgrade = !r.IgnoreCutoff && !MeetsQualityCutoff(tier, prof)
	return tr
}

func mapCountsToBuckets(m map[string]int, limit int) []worker.StatBucket {
	if len(m) == 0 {
		return nil
	}
	out := make([]worker.StatBucket, 0, len(m))
	for k, v := range m {
		out = append(out, worker.StatBucket{Label: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Label < out[j].Label
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ExportPlaylistM3U implements ExportPlaylistM3U.
func (b *StoreBackend) ExportPlaylistM3U(ctx context.Context, smartView string) (string, error) {
	var out strings.Builder
	if err := b.StreamPlaylistM3U(ctx, smartView, &out); err != nil {
		return "", err
	}
	return out.String(), nil
}

// StreamPlaylistM3U writes an M3U playlist directly to dst without buffering the full payload.
func (b *StoreBackend) StreamPlaylistM3U(ctx context.Context, smartView string, dst io.Writer) error {
	var tracks []TrackRow
	switch {
	case strings.HasPrefix(smartView, "release:"):
		mbid := strings.TrimPrefix(smartView, "release:")
		detail, err := b.GetReleaseDetail(ctx, mbid)
		if err != nil {
			return err
		}
		for _, tr := range detail.Tracks {
			if tr.Owned && tr.Path != "" {
				tracks = append(tracks, tr)
			}
		}
	case strings.HasPrefix(smartView, "local:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(smartView, "local:"), 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("invalid local track id")
		}
		detail, err := b.GetLocalAlbumDetail(ctx, domain.NewTrackAlbumRef(id))
		if err != nil {
			return err
		}
		tracks = detail.Tracks
	default:
		view, err := b.GetStats(ctx, smartView)
		if err != nil {
			return err
		}
		tracks = view.Tracks
	}
	if _, err := io.WriteString(dst, "#EXTM3U\n"); err != nil {
		return fmt.Errorf("write m3u header: %w", err)
	}
	for _, tr := range tracks {
		sec := tr.DurationMS / 1000
		if _, err := fmt.Fprintf(dst, "#EXTINF:%d,%s - %s\n%s\n", sec, tr.ArtistCredit, tr.Title, tr.Path); err != nil {
			return fmt.Errorf("write m3u entry: %w", err)
		}
	}
	return nil
}

// ExportInventoryCSV implements ExportInventoryCSV.
func (b *StoreBackend) ExportInventoryCSV(ctx context.Context) (string, error) {
	var buf strings.Builder
	if err := b.StreamInventoryCSV(ctx, &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// StreamInventoryCSV writes the inventory CSV directly to dst without buffering the full payload.
func (b *StoreBackend) StreamInventoryCSV(ctx context.Context, dst io.Writer) error {
	view, err := b.GetStats(ctx, "")
	if err != nil {
		return err
	}
	w := csv.NewWriter(dst)
	_ = w.Write([]string{"id", "path", "artist", "title", "disc", "track", "duration_ms", "quality", "read_only", "release_mbid", "recording_mbid"})
	for _, tr := range view.Tracks {
		_ = w.Write([]string{
			fmt.Sprintf("%d", tr.ID), tr.Path, tr.ArtistCredit, tr.Title,
			fmt.Sprintf("%d", tr.DiscNumber), fmt.Sprintf("%d", tr.TrackNumber),
			fmt.Sprintf("%d", tr.DurationMS), tr.QualityLabel, fmt.Sprintf("%t", tr.ReadOnly),
			tr.ReleaseMBID, tr.RecordingMBID,
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("flush inventory csv: %w", err)
	}
	return nil
}

// UndoAudit implements UndoAudit.
func (b *StoreBackend) UndoAudit(ctx context.Context, id int64) error {
	if err := b.audit.Undo(ctx, id, b.guard, b.tagBackend); err != nil {
		return err
	}
	b.refreshAfterSingleUndo(ctx, id)
	return nil
}
