package app

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

const settingsCacheTTL = 30 * time.Second

func (b *StoreBackend) populateSlskdHealthFields(sv *SettingsView) {
	if b.health == nil || !sv.Downloaders.IsSourceEnabled("slskd") {
		return
	}
	sl := b.health.Slskd()
	sv.SlskdConfigured = sl.Configured
	sv.SlskdReachable = sl.Reachable
	sv.SlskdNotSharing = sl.NotSharing
	sv.SlskdSharedFiles = sl.SharedFiles
	sv.SlskdShareAutoRescan = sl.ShareAutoRescan
	sv.SlskdUploadThrottled = sl.HasUploadThrottle()
}

func (b *StoreBackend) refreshLiveSettingsFields(sv *SettingsView) {
	if b.scheduler != nil {
		sv.SleepConfig = b.scheduler.Config()
		sv.ScheduleMode = string(b.scheduler.Mode(time.Now()))
	}
	b.populateSlskdHealthFields(sv)
}

func (b *StoreBackend) preloadSettingsInputs(ctx context.Context) (states map[string]string, belowCutoff int, importLists []ImportListRow) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func(ctx context.Context) {
		defer wg.Done()
		states = b.getStatesMap(ctx, []string{
			"path_rules",
			"default_monitoring_rule",
			store.StateKeySleepConfig,
			"hygiene_config",
			"release_prefs",
			"coverart_config",
			store.StateKeyLyricsConfig,
			store.StateKeyDownloaderConfig,
			"daily_backup_config",
			store.StateKeyDirectoryConfig,
			"upgrade_policy",
		})
	}(ctx)
	go func(ctx context.Context) {
		defer wg.Done()
		belowCutoff = b.cachedBelowCutoffCount(ctx)
	}(ctx)
	go func(ctx context.Context) {
		defer wg.Done()
		importLists = b.loadImportListsSilent(ctx)
	}(ctx)
	wg.Wait()
	return states, belowCutoff, importLists
}

// GetSettings implements GetSettings.
func (b *StoreBackend) GetSettings(ctx context.Context) (SettingsView, error) {
	b.settingsMu.Lock()
	if b.settingsValid && time.Since(b.settingsCachedAt) < settingsCacheTTL {
		sv := b.settingsCached
		b.settingsMu.Unlock()
		b.refreshLiveSettingsFields(&sv)
		return sv, nil
	}
	b.settingsMu.Unlock()

	states, belowCutoff, importLists := b.preloadSettingsInputs(ctx)

	if r, found, err := stateGet[tagger.PathRulesConfig](ctx, b, states, store.StateKeyPathRules); err == nil && found {
		b.mu.Lock()
		b.pathRules = r
		b.mu.Unlock()
	}
	if dr, found, err := stateGet[MonitoringRule](ctx, b, states, "default_monitoring_rule"); err == nil && found {
		b.mu.Lock()
		b.defaultRule = dr
		b.defaultRuleLoaded = true
		b.mu.Unlock()
	}
	if savedSleep, found, err := stateGet[worker.SleepConfig](ctx, b, states, store.StateKeySleepConfig); err == nil && found && b.scheduler != nil {
		b.scheduler.UpdateConfig(savedSleep)
	}
	if savedHygiene, found, err := stateGet[worker.HygieneConfig](ctx, b, states, store.StateKeyHygieneConfig); err == nil && found {
		b.mu.Lock()
		b.hygiene = savedHygiene
		b.mu.Unlock()
	}
	if savedPrefs, found, err := stateGet[worker.ReleasePreferences](ctx, b, states, store.StateKeyReleasePrefs); err == nil && found {
		b.mu.Lock()
		b.releasePrefs = savedPrefs
		b.mu.Unlock()
	}

	b.mu.RLock()
	rules := b.pathRules
	defRule := b.defaultRule
	hyg := b.hygiene
	prefs := b.releasePrefs
	b.mu.RUnlock()

	sample := tagger.PathTemplateData{
		AlbumArtist: "Example Artist", Artist: "Guest Artist", Album: "Example Album",
		Title: "Opening Theme", DiscNumber: 2, TrackNumber: 4, MultiDisc: true, Year: 2024, ReleaseType: "Album",
	}

	var health []HealthCheckItem
	for _, bin := range []string{"ffmpeg", "ffprobe", "yt-dlp"} {
		p, err := exec.LookPath(bin)
		health = append(health, HealthCheckItem{Name: "Binary: " + bin, OK: err == nil, Detail: p})
	}
	var writable, readOnly []string
	var rootStatuses []RootStatus
	if b.guard != nil {
		wRoots, rRoots := b.guard.Roots()
		writable = append(writable, wRoots...)
		readOnly = append(readOnly, rRoots...)
		for _, r := range writable {
			rs := ProbeRootStatus(r, "rw")
			rootStatuses = append(rootStatuses, rs)
			health = append(health, HealthCheckItem{Name: "Writable Root: " + r, OK: rs.Exists && rs.Writable, Detail: r})
		}
		for _, r := range readOnly {
			rs := ProbeRootStatus(r, "ro")
			rootStatuses = append(rootStatuses, rs)
			health = append(health, HealthCheckItem{Name: "Read-Only Root: " + r, OK: rs.Exists, Detail: r})
		}
	}

	coverCfg := b.getCoverArtConfigWithStates(ctx, states)
	lyricsCfg := b.getLyricsConfigWithStates(ctx, states)
	dlCfg := b.loadDownloaderConfigWithStates(ctx, states)
	dailyBackup := worker.DailyBackupConfig{Enabled: true, RetainCount: 7}
	if savedBackup, ok, _ := stateGet[worker.DailyBackupConfig](ctx, b, states, "daily_backup_config"); ok {
		dailyBackup = savedBackup
	}
	if dailyBackup.RetainCount <= 0 {
		dailyBackup.RetainCount = 7
	}
	presets, _ := b.ListMonitoringPresets(ctx)
	legacyCustomCount, legacyScopeAllCount, legacyAlbumEPCount := b.countLegacyMonitoringRules(ctx)

	sv := SettingsView{
		CoverArt:                 coverCfg,
		LyricsConfig:             lyricsCfg,
		PathRules:                rules,
		SleepConfig:              b.scheduler.Config(),
		ScheduleMode:             string(b.scheduler.Mode(time.Now())),
		HygieneConfig:            hyg,
		ReleasePrefs:             prefs,
		DefaultRule:              defRule,
		MonitoringPresets:        presets,
		LegacyCustomRuleCount:    legacyCustomCount,
		LegacyScopeAllCount:      legacyScopeAllCount,
		LegacyCustomAlbumEPCount: legacyAlbumEPCount,
		Health:                   health,
		WritableRoots:            writable,
		ReadOnlyRoots:            readOnly,
		PreviewStandard:          tagger.FormatPathTemplate("/library", rules.StandardTemplate, sample, ".flac"),
		PreviewComp:              tagger.FormatPathTemplate("/library", rules.CompilationTemplate, sample, ".flac"),
		PreviewSingle:            tagger.FormatPathTemplate("/library", rules.SingleTemplate, sample, ".flac"),
		Downloaders:              dlCfg,
		Directories:              b.loadDirectoryConfigWithStates(ctx, states),
		UpgradePolicy:            b.loadUpgradePolicyWithStates(ctx, states),
		BelowCutoffCount:         belowCutoff,
		RootStatuses:             rootStatuses,
		DailyBackup:              dailyBackup,
		ImportLists:              importLists,
	}
	b.populateSlskdHealthFields(&sv)
	b.settingsMu.Lock()
	b.settingsCached = sv
	b.settingsCachedAt = time.Now()
	b.settingsValid = true
	b.settingsMu.Unlock()
	return sv, nil
}

// SavePathRules implements SavePathRules.
func (b *StoreBackend) SavePathRules(ctx context.Context, rules tagger.PathRulesConfig, defaultRule MonitoringRule) error {
	if err := tagger.ValidatePathRules(rules); err != nil {
		return err
	}
	b.mu.Lock()
	b.pathRules = rules
	b.defaultRule = defaultRule
	b.defaultRuleLoaded = true
	b.artistAssignments = make(map[string]domain.ArtistRuleAssignment)
	b.mu.Unlock()
	b.invalidateSettingsCache()
	if err := stateSet(ctx, b, store.StateKeyPathRules, rules); err != nil {
		return err
	}
	return stateSet(ctx, b, "default_monitoring_rule", defaultRule)
}

func (b *StoreBackend) countLegacyMonitoringRules(ctx context.Context) (customCount, scopeAllCount, albumEPCount int) {
	if b.st == nil || !b.st.HasDB() {
		return 0, 0, 0
	}
	assignments, err := b.st.Artists().ListArtistRuleAssignments(ctx)
	if err != nil {
		return 0, 0, 0
	}
	for _, a := range assignments {
		if strings.EqualFold(strings.TrimSpace(a.Mode), domain.RuleModeCustom) {
			customCount++
			if isAlbumEPOnlyRule(a.Rule) {
				albumEPCount++
			}
		}
		if strings.EqualFold(strings.TrimSpace(a.Rule.Scope), "all") && !strings.EqualFold(strings.TrimSpace(a.Mode), domain.RuleModeDefault) {
			scopeAllCount++
		}
	}
	return customCount, scopeAllCount, albumEPCount
}

func isAlbumEPOnlyRule(r MonitoringRule) bool {
	if len(r.SecondaryTypes) > 0 {
		return false
	}
	if len(r.PrimaryTypes) == 0 || len(r.PrimaryTypes) > 2 {
		return false
	}
	for _, pt := range r.PrimaryTypes {
		if !strings.EqualFold(strings.TrimSpace(pt), "Album") && !strings.EqualFold(strings.TrimSpace(pt), "EP") {
			return false
		}
	}
	return true
}

// ResetLegacyCustomArtistsToDefault switches legacy custom (or scope="all") artist rules to Default mode.
func (b *StoreBackend) ResetLegacyCustomArtistsToDefault(ctx context.Context, albumEPOnly bool) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, nil
	}
	assignments, err := b.st.Artists().ListArtistRuleAssignments(ctx)
	if err != nil {
		return 0, err
	}
	updated := 0
	for mbid, a := range assignments {
		isCustom := strings.EqualFold(strings.TrimSpace(a.Mode), domain.RuleModeCustom)
		isScopeAll := strings.EqualFold(strings.TrimSpace(a.Rule.Scope), "all") && !strings.EqualFold(strings.TrimSpace(a.Mode), domain.RuleModeDefault)
		if albumEPOnly {
			if !isCustom || !isAlbumEPOnlyRule(a.Rule) {
				continue
			}
		} else if !isCustom && !isScopeAll {
			continue
		}
		if err := b.UpdateArtistRuleAssignment(ctx, mbid, domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}); err != nil {
			return updated, err
		}
		updated++
	}
	b.invalidateSettingsCache()
	return updated, nil
}

// PreviewOrganize implements PreviewOrganize.
func (b *StoreBackend) PreviewOrganize(ctx context.Context) (tagger.OrganizePlan, error) {
	if b.guard == nil || b.tagBackend == nil {
		return tagger.OrganizePlan{}, nil
	}
	b.mu.RLock()
	rules := b.pathRules
	b.mu.RUnlock()
	if err := tagger.ValidatePathRules(rules); err != nil {
		return tagger.OrganizePlan{}, err
	}
	wRoots, _ := b.guard.Roots()
	return tagger.PlanOrganize(ctx, wRoots, rules, b.tagBackend, b.guard, matcher.IsAudioFile)
}

// TriggerOrganizeAsync runs ExecuteOrganize in a tracked background goroutine with actor context preserved.
func (b *StoreBackend) TriggerOrganizeAsync(ctx context.Context) error {
	actor := domain.ActorFromContext(ctx)
	b.goTracked(ctx, func(bgCtx context.Context) {
		runCtx, cancel := context.WithTimeout(bgCtx, 15*time.Minute)
		defer cancel()
		if actor != "" {
			runCtx = domain.WithActor(runCtx, actor)
		}
		if moved, err := b.ExecuteOrganize(runCtx); err != nil {
			log.Printf("ERROR async organize failed: %v", err)
		} else {
			log.Printf("async organize completed (%d file(s) moved)", moved)
			b.InvalidateCatalogCaches()
		}
	})
	return nil
}

// ExecuteOrganize implements ExecuteOrganize.
func (b *StoreBackend) ExecuteOrganize(ctx context.Context) (int, error) {
	plan, err := b.PreviewOrganize(ctx)
	if err != nil {
		return 0, err
	}
	moved, err := tagger.ExecuteOrganize(ctx, plan, b.guard)
	if moved > 0 && b.st != nil && b.st.HasDB() {
		recorded := 0
		for _, act := range plan.Actions {
			if act.Status != "move" {
				continue
			}
			if recorded >= moved {
				break
			}
			if _, statErr := os.Stat(act.Dst); statErr == nil {
				hash, _ := worker.FileSHA256(act.Dst)
				if txErr := b.st.InTx(ctx, "organize_move tx", func(txSt *store.Store) error {
					if uErr := txSt.Tracks().UpdateTrackPathByOldPath(ctx, act.Src, act.Dst); uErr != nil {
						return uErr
					}
					if uErr := txSt.Tracks().UpdateTrackMetaPath(ctx, act.Src, act.Dst); uErr != nil {
						return uErr
					}
					if rErr := txSt.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
						return rErr
					}
					_, aErr := b.audit.RecordWithStore(ctx, txSt, "organize_move", act.Dst, "moved from "+act.Src, worker.UndoKindMoveBack, worker.MoveBackPayload{
						CurrentPath:    act.Dst,
						OriginalPath:   act.Src,
						ExpectedSHA256: hash,
					})
					return aErr
				}); txErr != nil {
					return moved, txErr
				}
				recorded++
			}
		}
	}
	if moved > 0 {
		b.triggerSubsonicScan(ctx)
	}
	if err != nil {
		return moved, err
	}
	return moved, nil
}

// SaveDailyBackupConfig persists the automated daily backup configuration.
func (b *StoreBackend) SaveDailyBackupConfig(ctx context.Context, cfg worker.DailyBackupConfig) error {
	if cfg.RetainCount <= 0 {
		cfg.RetainCount = 7
	}
	b.invalidateSettingsCache()
	return stateSet(ctx, b, "daily_backup_config", cfg)
}

// ExportBackup implements ExportBackup.
func (b *StoreBackend) ExportBackup(ctx context.Context) (BackupSnapshot, error) {
	artists, err := b.ListArtists(ctx)
	if err != nil {
		return BackupSnapshot{}, err
	}
	wanted, err := b.ListWanted(ctx, "")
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
	}, nil
}

// ImportBackup implements ImportBackup.
func (b *StoreBackend) ImportBackup(ctx context.Context, snap BackupSnapshot) error {
	if err := b.importBackupSettings(ctx, snap); err != nil {
		return err
	}
	if err := b.SetQueuePaused(ctx, snap.QueuePaused); err != nil {
		return err
	}
	presetIDByName, presetIDByOldID, err := b.importBackupPresets(ctx, snap.Presets)
	if err != nil {
		return err
	}
	for _, a := range snap.Artists {
		if !domain.IsValidMBID(a.MBID) || a.Name == "" {
			continue
		}
		asgn := assignmentForBackupArtist(a, presetIDByName, presetIDByOldID)
		if err := b.AddArtistWithAssignment(ctx, a.MBID, a.Name, asgn); err != nil {
			return err
		}
		if !a.Monitored && b.st != nil && b.st.HasDB() {
			if err := b.st.Artists().SetArtistMonitored(ctx, a.MBID, false); err != nil {
				return err
			}
		}
	}
	for _, w := range snap.Wanted {
		if err := b.restoreWantedRow(ctx, w); err != nil {
			return err
		}
	}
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
	switch strings.ToLower(strings.TrimSpace(a.RuleMode)) {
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
		if strings.TrimSpace(a.Rule.Scope) != "" {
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
		if err := b.SaveExtendedSettings(ctx, sleepCfg, hygCfg, relPrefs); err != nil {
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
	return nil
}

func (b *StoreBackend) restoreWantedRow(ctx context.Context, w WantedRow) error {
	title := strings.TrimSpace(w.Title)
	artist := strings.TrimSpace(w.ArtistName)
	if title == "" || artist == "" {
		return nil
	}
	kind := domain.WantedKind(strings.ToLower(strings.TrimSpace(string(w.Kind))))
	if kind != domain.WantedKindRelease && kind != domain.WantedKindRecording {
		return nil
	}
	if w.Status != domain.WantedStatusImported && w.Status != domain.WantedStatusFailed {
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
	if kind == domain.WantedKindRecording && domain.IsValidMBID(w.RecordingMBID) {
		ins.RecordingMBID = domain.NormalizeMBID(w.RecordingMBID)
	}
	wid, err := b.st.Wanted().InsertWanted(ctx, ins)
	if err != nil {
		return err
	}
	if w.Status == domain.WantedStatusFailed && w.LastError != "" {
		_ = b.st.Wanted().UpdateWantedStatus(ctx, wid, string(domain.WantedStatusFailed), w.LastError)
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
	b.homeCacheMu.Lock()
	cacheWarm := !b.statsCachedAt.IsZero() && b.statsCachedSeq == seq && time.Since(b.statsCachedAt) < statsCacheTTL
	cachedView := b.statsCached
	b.homeCacheMu.Unlock()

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
		b.homeCacheMu.Lock()
		b.statsCached = view
		b.statsCachedAt = time.Now()
		b.statsCachedSeq = seq
		b.homeCacheMu.Unlock()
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
	b.homeCacheMu.Lock()
	total, hasTotal := b.smartCountsCached[smartKey]
	if b.statsCachedSeq != seq {
		hasTotal = false
	}
	b.homeCacheMu.Unlock()
	if !hasTotal {
		var err error
		total, err = b.st.Tracks().CountSmartViewTracks(qCtx, smartView, excludeLossless)
		if err != nil {
			return view, 0, err
		}
		b.homeCacheMu.Lock()
		if b.smartCountsCached == nil || b.statsCachedSeq != seq {
			b.smartCountsCached = make(map[string]int)
		}
		b.smartCountsCached[smartKey] = total
		b.homeCacheMu.Unlock()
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
		detail, err := b.GetLocalAlbumDetail(ctx, id)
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

// ListAudit implements ListAudit.
func (b *StoreBackend) ListAudit(ctx context.Context, actionFilter string) ([]worker.AuditEntry, error) {
	return b.audit.List(ctx, actionFilter, 100)
}

// UndoAudit implements UndoAudit.
func (b *StoreBackend) UndoAudit(ctx context.Context, id int64) error {
	if err := b.audit.Undo(ctx, id, b.guard, b.tagBackend); err != nil {
		return err
	}
	b.refreshAfterSingleUndo(ctx, id)
	return nil
}

// SaveExtendedSettings implements SaveExtendedSettings.
func (b *StoreBackend) SaveExtendedSettings(ctx context.Context, sleepCfg worker.SleepConfig, hygieneCfg worker.HygieneConfig, prefs worker.ReleasePreferences) error {
	b.mu.Lock()
	b.hygiene = hygieneCfg
	b.releasePrefs = prefs
	b.mu.Unlock()
	if b.scheduler != nil {
		b.scheduler.UpdateConfig(sleepCfg)
	}
	_ = stateSet(ctx, b, store.StateKeySleepConfig, sleepCfg)
	_ = stateSet(ctx, b, store.StateKeyHygieneConfig, hygieneCfg)
	_ = stateSet(ctx, b, store.StateKeyReleasePrefs, prefs)
	b.invalidateSettingsCache()
	_, _ = b.audit.Record(ctx, "settings_update", "extended", "updated sleep/hygiene/release preferences", "", nil)
	return nil
}

// TriggerReplayGainPass runs an immediate ReplayGain tagging pass for albums missing loudness cache entries.
func (b *StoreBackend) TriggerReplayGainPass(ctx context.Context) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	if b.tagBackend == nil {
		return 0, fmt.Errorf("tagger unavailable")
	}
	n, err := worker.RunReplayGainPass(ctx, b.st, b.tagBackend, b.guard)
	if err == nil && n > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return n, err
}

// ToggleSleepMode implements ToggleSleepMode.
func (b *StoreBackend) ToggleSleepMode(ctx context.Context, manualSleep bool) error {
	if b.scheduler != nil {
		b.scheduler.SetManualSleep(manualSleep)
		_ = stateSet(ctx, b, store.StateKeySleepConfig, b.scheduler.Config())
	}
	b.invalidateSettingsCache()
	_, _ = b.audit.Record(ctx, "sleep_toggle", "scheduler", fmt.Sprintf("manual_sleep=%t", manualSleep), "", nil)
	return nil
}

func (b *StoreBackend) loadUpgradePolicy(ctx context.Context) UpgradePolicy {
	return b.loadUpgradePolicyWithStates(ctx, nil)
}

func (b *StoreBackend) loadUpgradePolicyWithStates(ctx context.Context, preloaded map[string]string) UpgradePolicy {
	pol := DefaultUpgradePolicy()
	if saved, ok, _ := stateGet[UpgradePolicy](ctx, b, preloaded, store.StateKeyUpgradePolicy); ok {
		pol = saved
	}
	if pol.MaxPerRun <= 0 {
		pol.MaxPerRun = 5
	}
	if pol.CooldownHours <= 0 {
		pol.CooldownHours = 72
	}
	return pol
}

// SaveUpgradePolicy implements SaveUpgradePolicy.
func (b *StoreBackend) SaveUpgradePolicy(ctx context.Context, policy UpgradePolicy) error {
	if policy.MaxPerRun <= 0 {
		policy.MaxPerRun = 5
	}
	if policy.CooldownHours <= 0 {
		policy.CooldownHours = 72
	}
	b.invalidateSettingsCache()
	return stateSet(ctx, b, store.StateKeyUpgradePolicy, policy)
}

const upgradeTrackCooldown = 7 * 24 * time.Hour

// QueueQualityUpgrades implements QueueQualityUpgrades.
func (b *StoreBackend) QueueQualityUpgrades(ctx context.Context) (int, error) {
	if b.st == nil || !b.st.HasDB() || b.queue == nil {
		return 0, nil
	}
	if b.health != nil {
		if sl := b.health.Slskd(); sl.Configured && sl.NotSharing {
			log.Printf("upgrade queue pass skipped: slskd reports 0 shared files (anti-leech guard)")
			return 0, nil
		}
	}
	pol := b.loadUpgradePolicy(ctx)
	maxRun := min(max(pol.MaxPerRun, 1), 25)
	cooldown := max(pol.CooldownHours, 1)

	b.mu.RLock()
	defProf := QualityProfileForRule(b.defaultRule)
	b.mu.RUnlock()
	tracks, err := b.loadUpgradeCandidateTracks(ctx, pol, defProf)
	if err != nil {
		return 0, err
	}
	monitoredReleases := b.loadMonitoredReleaseSet(ctx)
	activeWanted := b.loadActiveWantedMBIDSet(ctx)
	okTitleArtist := buildCutoffSatisfiedTrackSet(tracks)

	queued := 0
	seenRel := make(map[string]bool)
	for _, tr := range tracks {
		if queued >= maxRun {
			break
		}
		if !tr.NeedsUpgrade {
			continue
		}
		relNorm := domain.NormalizeMBID(tr.ReleaseMBID)
		if relNorm == "" || activeWanted[relNorm] || !monitoredReleases[relNorm] {
			continue
		}
		if b.ShouldSkipUpgradeTrack(ctx, tr, pol, defProf, seenRel, okTitleArtist) {
			continue
		}
		seenRel[tr.ReleaseMBID] = true
		wantTitle := domain.FirstNonEmpty(tr.AlbumTitle, tr.Title)
		if _, err := b.AddWanted(ctx, domain.WantedKindRelease, tr.ReleaseMBID, tr.ArtistCredit, wantTitle); err == nil {
			b.recordUpgradeAttempt(ctx, tr.ReleaseMBID, tracks)
			queued++
		}
	}
	log.Printf("upgrade queue pass: queued %d release(s) (cap %d, min_age=%dd, cooldown=%dh)", queued, maxRun, pol.MinAgeDays, cooldown)
	return queued, nil
}

func (b *StoreBackend) loadUpgradeCandidateTracks(ctx context.Context, pol UpgradePolicy, defProf judge.QualityProfile) ([]TrackRow, error) {
	excludeLossless := MeetsQualityCutoff(judge.TierFLACStandard, defProf) && MeetsQualityCutoff(judge.TierOtherLossless, defProf)
	dbRows, err := b.st.Tracks().ListTracksCandidateCutoff(ctx, "", excludeLossless)
	if err != nil {
		return nil, err
	}
	var minAgeCutoff time.Time
	if pol.MinAgeDays > 0 {
		minAgeCutoff = time.Now().UTC().AddDate(0, 0, -pol.MinAgeDays)
	}
	tracks := make([]TrackRow, 0, len(dbRows))
	for _, r := range dbRows {
		if !minAgeCutoff.IsZero() && !r.CreatedAt.IsZero() && r.CreatedAt.After(minAgeCutoff) {
			continue
		}
		tracks = append(tracks, mapStoreTrackToWebTrackRow(r, defProf))
	}
	return tracks, nil
}

func (b *StoreBackend) loadActiveWantedMBIDSet(ctx context.Context) map[string]bool {
	activeWanted := make(map[string]bool)
	wanted, err := b.ListWanted(ctx, "")
	if err != nil {
		return activeWanted
	}
	for _, w := range wanted {
		if w.Status == domain.WantedStatusPending || w.Status == domain.WantedStatusSearching || w.Status == domain.WantedStatusDownloading {
			if mbid := domain.NormalizeMBID(w.ActiveMBID()); mbid != "" {
				activeWanted[mbid] = true
			}
		}
	}
	return activeWanted
}

func (b *StoreBackend) recordUpgradeAttempt(ctx context.Context, releaseMBID string, tracks []TrackRow) {
	now := time.Now().UTC()
	_ = stateSet(ctx, b, "upgrade_attempt:"+releaseMBID, now)
	for _, relTr := range tracks {
		if !relTr.NeedsUpgrade || !strings.EqualFold(relTr.ReleaseMBID, releaseMBID) {
			continue
		}
		if relTr.ID > 0 {
			_ = stateSet(ctx, b, "upgrade_attempt_track:"+strconv.FormatInt(relTr.ID, 10), now)
		}
		if domain.IsValidMBID(relTr.RecordingMBID) {
			_ = stateSet(ctx, b, "upgrade_attempt_rec:"+domain.NormalizeMBID(relTr.RecordingMBID), now)
		}
	}
}

func (b *StoreBackend) loadMonitoredReleaseSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	if b.st == nil || !b.st.HasDB() {
		return out
	}
	rgs, err := b.st.Artists().ListMonitoredReleaseGroupsWithCounts(ctx)
	if err != nil || len(rgs) == 0 {
		return out
	}
	monitoredRGs := make(map[string]bool, len(rgs))
	for _, rg := range rgs {
		monitoredRGs[domain.NormalizeMBID(rg.ReleaseGroupMBID)] = true
	}
	relToRG, err := b.st.Artists().ListReleaseToRGMap(ctx)
	if err != nil {
		return out
	}
	for relMBID, rgMBID := range relToRG {
		if monitoredRGs[domain.NormalizeMBID(rgMBID)] {
			out[domain.NormalizeMBID(relMBID)] = true
		}
	}
	return out
}

func buildCutoffSatisfiedTrackSet(tracks []TrackRow) map[string]bool {
	out := make(map[string]bool)
	for _, tr := range tracks {
		if tr.NeedsUpgrade && !tr.IgnoreCutoff {
			continue
		}
		if tr.Path != "" {
			if _, err := os.Stat(tr.Path); err != nil {
				continue
			}
		}
		k := matcher.IdentityKey(tr.ArtistCredit, tr.Title)
		if k != "|" {
			out[k] = true
		}
	}
	return out
}

// ShouldSkipUpgradeTrack reports whether an existing track should be skipped during upgrade evaluation.
func (b *StoreBackend) ShouldSkipUpgradeTrack(ctx context.Context, tr TrackRow, pol UpgradePolicy, prof judge.QualityProfile, seenRel map[string]bool, okTitleArtist map[string]bool) bool {
	if pol.SkipReadOnly && tr.ReadOnly {
		return true
	}
	if tr.ReleaseMBID == "" || seenRel[tr.ReleaseMBID] {
		return true
	}
	if pol.RequireReleaseMBID && !domain.IsValidMBID(tr.ReleaseMBID) {
		return true
	}
	if tr.IgnoreCutoff {
		return true
	}
	if tr.RecordingMBID == "" && isLosslessExt(tr.Path) && strings.Contains(strings.ToLower(tr.QualityLabel), "unverified") {
		return true
	}
	if okTitleArtist[matcher.IdentityKey(tr.ArtistCredit, tr.Title)] {
		return true
	}
	if b.hasExistingRecordingMeetingCutoff(ctx, tr.RecordingMBID, tr.Path, prof) {
		return true
	}
	if active, _ := b.st.Wanted().HasActiveWantedForRelease(ctx, tr.ReleaseMBID); active {
		return true
	}
	if tr.RecordingMBID != "" {
		if active, _ := b.st.Wanted().HasNonFailedWantedForRecording(ctx, tr.RecordingMBID, tr.ArtistCredit, tr.Title); active {
			return true
		}
	}
	if pol.MinAgeDays > 0 {
		if row, ok, err := b.st.Tracks().GetTrackByID(ctx, tr.ID); err == nil && ok {
			if time.Since(row.CreatedAt) < time.Duration(pol.MinAgeDays)*24*time.Hour {
				return true
			}
		}
	}
	return b.isUpgradeCooldownActive(ctx, tr, pol)
}

func (b *StoreBackend) isUpgradeCooldownActive(ctx context.Context, tr TrackRow, pol UpgradePolicy) bool {
	var lastAttempt time.Time
	cooldown := max(pol.CooldownHours, 1)
	if ok, _ := b.getStateJSON(ctx, "upgrade_attempt:"+tr.ReleaseMBID, &lastAttempt); ok {
		if time.Since(lastAttempt) < time.Duration(cooldown)*time.Hour {
			return true
		}
	}
	if tr.ID > 0 {
		var trackAttempt time.Time
		if ok, _ := b.getStateJSON(ctx, "upgrade_attempt_track:"+strconv.FormatInt(tr.ID, 10), &trackAttempt); ok {
			if time.Since(trackAttempt) < upgradeTrackCooldown {
				return true
			}
		}
	}
	if domain.IsValidMBID(tr.RecordingMBID) {
		var recAttempt time.Time
		if ok, _ := b.getStateJSON(ctx, "upgrade_attempt_rec:"+domain.NormalizeMBID(tr.RecordingMBID), &recAttempt); ok {
			if time.Since(recAttempt) < upgradeTrackCooldown {
				return true
			}
		}
	}
	return false
}

func (b *StoreBackend) hasExistingRecordingMeetingCutoff(ctx context.Context, recordingMBID, currentPath string, prof judge.QualityProfile) bool {
	if !domain.IsValidMBID(recordingMBID) {
		return false
	}
	qRows, err := b.st.Tracks().ListTrackQualityByRecording(ctx, recordingMBID)
	if err != nil {
		return false
	}
	for _, qr := range qRows {
		if qr.Path == "" {
			continue
		}
		if _, err := os.Stat(qr.Path); err != nil {
			continue
		}
		if qr.IgnoreCutoff {
			return true
		}
		tier := judge.ClassifyAdvertisedQuality(qr.Path, qr.BitrateKbps, qr.BitDepth, qr.SampleRate)
		if qr.Path != currentPath && MeetsQualityCutoff(tier, prof) {
			return true
		}
	}
	return false
}

// GetCoverArtConfig implements GetCoverArtConfig.
func (b *StoreBackend) GetCoverArtConfig(ctx context.Context) coverart.Config {
	return b.getCoverArtConfigWithStates(ctx, nil)
}

func (b *StoreBackend) getCoverArtConfigWithStates(ctx context.Context, preloaded map[string]string) coverart.Config {
	b.settingsMu.Lock()
	if b.coverArtValid {
		cfg := b.coverArtCached
		b.settingsMu.Unlock()
		return cfg
	}
	b.settingsMu.Unlock()

	b.mu.RLock()
	base := b.coverArtCfg
	b.mu.RUnlock()
	cfg := coverart.NormalizeConfig(base)
	if stored, ok, _ := stateGet[coverart.Config](ctx, b, preloaded, store.StateKeyCoverArtConfig); ok {
		b.decryptCoverArtConfig(&stored)
		cfg = coverart.NormalizeConfig(stored)
	}
	b.settingsMu.Lock()
	b.coverArtCached = cfg
	b.coverArtValid = true
	b.settingsMu.Unlock()
	return cfg
}

func (b *StoreBackend) decryptCoverArtConfig(cfg *coverart.Config) {
	key := b.secretKeyBytes()
	if len(key) != 32 {
		return
	}
	if dec, err := store.DecryptSecret(key, cfg.FanartTVAPIKey); err == nil {
		cfg.FanartTVAPIKey = dec
	}
	if dec, err := store.DecryptSecret(key, cfg.DeezerARL); err == nil {
		cfg.DeezerARL = dec
	}
}

// SaveCoverArtConfig implements SaveCoverArtConfig.
func (b *StoreBackend) SaveCoverArtConfig(ctx context.Context, cfg coverart.Config) error {
	cfg = coverart.NormalizeConfig(cfg)
	b.invalidateSettingsCache()
	toSave := cfg
	if key := b.secretKeyBytes(); len(key) == 32 {
		if enc, err := store.EncryptSecret(key, toSave.FanartTVAPIKey); err == nil {
			toSave.FanartTVAPIKey = enc
		}
		if enc, err := store.EncryptSecret(key, toSave.DeezerARL); err == nil {
			toSave.DeezerARL = enc
		}
	}
	return stateSet(ctx, b, store.StateKeyCoverArtConfig, toSave)
}

// GetLyricsConfig implements GetLyricsConfig.
func (b *StoreBackend) GetLyricsConfig(ctx context.Context) lyrics.Config {
	return b.getLyricsConfigWithStates(ctx, nil)
}

func (b *StoreBackend) getLyricsConfigWithStates(ctx context.Context, preloaded map[string]string) lyrics.Config {
	cfg := lyrics.DefaultConfig()
	if stored, ok, _ := stateGet[lyrics.Config](ctx, b, preloaded, store.StateKeyLyricsConfig); ok {
		cfg = lyrics.NormalizeConfig(stored)
	}
	return cfg
}

// SaveLyricsConfig implements SaveLyricsConfig.
func (b *StoreBackend) SaveLyricsConfig(ctx context.Context, cfg lyrics.Config) error {
	cfg = lyrics.NormalizeConfig(cfg)
	b.invalidateSettingsCache()
	return stateSet(ctx, b, store.StateKeyLyricsConfig, cfg)
}

// TestConnections implements TestConnections.
func (b *StoreBackend) TestConnections(ctx context.Context) []HealthCheckItem {
	sv, _ := b.GetSettings(ctx)
	checks := append([]HealthCheckItem(nil), sv.Health...)
	dc := b.loadDownloaderConfig(ctx)
	probe := func(name, rawURL, hdrKey, hdrVal string) {
		u := strings.TrimSpace(rawURL)
		if u == "" {
			checks = append(checks, HealthCheckItem{Name: name, OK: false, Detail: "not configured"})
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(pctx, http.MethodGet, u, nil)
		if err != nil {
			checks = append(checks, HealthCheckItem{Name: name, OK: false, Detail: err.Error()})
			return
		}
		req.Header.Set("User-Agent", "music-daemon/0.1.0")
		if hdrKey != "" && hdrVal != "" {
			req.Header.Set(hdrKey, hdrVal)
		}
		resp, err := httpclient.NewClient(2 * time.Second).Do(req)
		if err != nil {
			checks = append(checks, HealthCheckItem{Name: name, OK: false, Detail: err.Error()})
			return
		}
		_ = resp.Body.Close()
		ok := resp.StatusCode >= 200 && resp.StatusCode < 500
		checks = append(checks, HealthCheckItem{Name: name, OK: ok, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)})
	}
	if strings.TrimSpace(dc.SlskdURL) != "" {
		probe("service:slskd", strings.TrimRight(dc.SlskdURL, "/")+"/api/v0/application", "X-API-Key", dc.SlskdAPIKey)
	} else {
		probe("service:slskd", "", "", "")
	}
	ytBin := strings.TrimSpace(dc.YtdlpBin)
	if ytBin == "" {
		ytBin = "yt-dlp"
	}
	if _, lpErr := exec.LookPath(ytBin); lpErr != nil {
		checks = append(checks, HealthCheckItem{Name: "service:ytdlp", OK: false, Detail: lpErr.Error()})
	} else {
		checks = append(checks, HealthCheckItem{Name: "service:ytdlp", OK: true, Detail: "binary found (" + ytBin + ")"})
	}
	if strings.TrimSpace(dc.SubsonicURL) != "" {
		checks = append(checks, probeSubsonicHealth(ctx, dc))
	} else {
		probe("service:opensubsonic", "", "", "")
	}
	if strings.TrimSpace(dc.AcoustIDAPIKey) != "" {
		checks = append(checks, HealthCheckItem{Name: "service:acoustid", OK: true, Detail: "API key configured"})
	} else {
		checks = append(checks, HealthCheckItem{Name: "service:acoustid", OK: false, Detail: "not configured"})
	}
	lbBase := strings.TrimRight(strings.TrimSpace(dc.ListenBrainzURL), "/")
	if lbBase == "" {
		lbBase = "https://api.listenbrainz.org"
	}
	probe("service:listenbrainz", lbBase+"/1/stats/sitewide/artists?count=1", "", "")
	probe("service:musicbrainz", "https://musicbrainz.org/ws/2/", "", "")
	return checks
}

// RefreshSlskdShares bypasses cached share counts by triggering a share rescan (best-effort)
// and re-querying slskd /api/v0/shares directly, updating the health registry.
func (b *StoreBackend) RefreshSlskdShares(ctx context.Context) error {
	dc := b.loadDownloaderConfig(ctx)
	if !dc.IsSourceEnabled("slskd") || strings.TrimSpace(dc.SlskdURL) == "" {
		if b.health != nil {
			b.health.SetSlskd(domain.SlskdHealthSnapshot{Configured: false})
		}
		return nil
	}
	cli := slskd.NewClient(dc.SlskdURL, slskd.WithAPIKey(dc.SlskdAPIKey))
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_ = cli.RescanShares(pctx)
	st, stErr := cli.TestConnection(pctx)
	shares, shErr := cli.GetShares(pctx)
	b.applySlskdRefreshSnapshot(st, stErr, shares, shErr)
	if stErr != nil {
		return stErr
	}
	return shErr
}

func probeSubsonicHealth(ctx context.Context, dc DownloaderConfig) HealthCheckItem {
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sc := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	if err := sc.Ping(pctx); err != nil {
		return HealthCheckItem{Name: "service:opensubsonic", OK: false, Detail: err.Error()}
	}
	st, stErr := sc.GetScanStatus(pctx)
	if stErr != nil {
		return HealthCheckItem{Name: "service:opensubsonic", OK: true, Detail: "authenticated"}
	}
	state := "idle"
	if st.Scanning {
		state = "scanning"
	}
	return HealthCheckItem{
		Name:   "service:opensubsonic",
		OK:     true,
		Detail: fmt.Sprintf("ok (%s, %d tracks / %d folders)", state, st.Count, st.FolderCount),
	}
}

// ProbeRootStatus checks existence and writability for a configured library root.
func ProbeRootStatus(path, mode string) RootStatus {
	rs := RootStatus{Path: path, Mode: mode}
	info, err := os.Stat(path)
	if err != nil {
		rs.Error = "missing"
		return rs
	}
	if !info.IsDir() {
		rs.Error = "not a directory"
		return rs
	}
	rs.Exists = true
	if mode == "rw" {
		tf, terr := os.CreateTemp(path, ".md-perm-*")
		if terr != nil {
			rs.Error = "not writable"
			return rs
		}
		name := tf.Name()
		_ = tf.Close()
		_ = os.Remove(name)
		rs.Writable = true
	}
	return rs
}

func probeBinaryVersion(ctx context.Context, name string, args ...string) BinaryVersionInfo {
	info := BinaryVersionInfo{Name: name}
	p, err := exec.LookPath(name)
	if err != nil {
		return info
	}
	info.Path = p
	info.Available = true
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(pCtx, p, args...).CombinedOutput()
	if err == nil || len(out) > 0 {
		line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
		if len(line) > 96 {
			line = line[:96] + "..."
		}
		info.Version = line
	}
	return info
}

func (b *StoreBackend) collectHealthDiagnostics(ctx context.Context) HealthDiagnostics {
	var d HealthDiagnostics
	b.mu.RLock()
	ytdlpBin := strings.TrimSpace(b.downloaderCfg.YtdlpBin)
	musicRoot := strings.TrimSpace(b.directoryCfg.MusicRoot)
	stagingRoot := strings.TrimSpace(b.directoryCfg.StagingRoot)
	quarantineDir := strings.TrimSpace(b.quarantineDir)
	b.mu.RUnlock()
	if ytdlpBin == "" {
		ytdlpBin = "yt-dlp"
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.Binaries = b.probeBinariesCached(ctx, ytdlpBin)
	}()
	for _, vol := range []struct{ label, path string }{
		{"Music Root", musicRoot},
		{"Staging Root", stagingRoot},
		{"Quarantine Dir", quarantineDir},
	} {
		if vol.path == "" {
			continue
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(vol.path, &st); err == nil {
			d.DiskVolumes = append(d.DiskVolumes, DiskVolumeInfo{
				Label:      vol.label,
				Path:       vol.path,
				FreeBytes:  st.Bavail * uint64(st.Bsize),
				TotalBytes: st.Blocks * uint64(st.Bsize),
			})
		}
	}
	if b.st != nil && b.st.HasDB() {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, d.FailedJobs, d.StaleJobs, _ = b.st.Jobs().CountJobHealth(ctx)
		}()
		go func() {
			defer wg.Done()
			d.ActiveWanted, d.FailedWanted, _, _ = b.st.Wanted().CountWantedHealth(ctx)
		}()
	}
	b.mu.RLock()
	hReg := b.health
	b.mu.RUnlock()
	if hReg != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.loadDownloaderConfig(ctx).IsSourceEnabled("slskd") {
				d.Slskd = hReg.Slskd()
			}
		}()
	}
	wg.Wait()
	return d
}

func (b *StoreBackend) probeBinariesCached(ctx context.Context, ytdlpBin string) []BinaryVersionInfo {
	const binDiagTTL = 30 * time.Minute
	b.binDiagMu.Lock()
	if len(b.binDiagCached) > 0 && b.binDiagYtdlp == ytdlpBin && time.Since(b.binDiagCachedAt) < binDiagTTL {
		out := append([]BinaryVersionInfo(nil), b.binDiagCached...)
		b.binDiagMu.Unlock()
		return out
	}
	b.binDiagMu.Unlock()

	v, _, _ := b.healthSF.Do("binaries:"+ytdlpBin, func() (any, error) {
		b.binDiagMu.Lock()
		if len(b.binDiagCached) > 0 && b.binDiagYtdlp == ytdlpBin && time.Since(b.binDiagCachedAt) < binDiagTTL {
			out := append([]BinaryVersionInfo(nil), b.binDiagCached...)
			b.binDiagMu.Unlock()
			return out, nil
		}
		b.binDiagMu.Unlock()

		specs := []struct {
			name string
			arg  string
		}{
			{"ffmpeg", "-version"},
			{"ffprobe", "-version"},
			{"fpcalc", "-version"},
			{ytdlpBin, "--version"},
		}
		out := make([]BinaryVersionInfo, len(specs))
		var wg sync.WaitGroup
		for i, sp := range specs {
			wg.Add(1)
			go func(idx int, name, arg string) {
				defer wg.Done()
				out[idx] = probeBinaryVersion(ctx, name, arg)
			}(i, sp.name, sp.arg)
		}
		wg.Wait()

		b.binDiagMu.Lock()
		b.binDiagCached = append([]BinaryVersionInfo(nil), out...)
		b.binDiagYtdlp = ytdlpBin
		b.binDiagCachedAt = time.Now()
		b.binDiagMu.Unlock()
		return out, nil
	})
	out, _ := v.([]BinaryVersionInfo)
	return out
}

func (b *StoreBackend) cachedBelowCutoffCount(ctx context.Context) int {
	const cutoffCountTTL = 30 * time.Second
	b.belowCutoffMu.Lock()
	if time.Since(b.belowCutoffCachedAt) < cutoffCountTTL {
		c := b.belowCutoffCached
		b.belowCutoffMu.Unlock()
		return c
	}
	b.belowCutoffMu.Unlock()
	if b.st == nil || !b.st.HasDB() {
		return 0
	}

	cnt := 0
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)
	if qRows, qErr := b.st.Tracks().ListUpgradeableQualityCounts(ctx); qErr == nil {
		for _, qr := range qRows {
			fakePath := "track"
			if qr.Format != "" {
				fakePath += "." + qr.Format
			}
			tier := judge.ClassifyAdvertisedQuality(fakePath, qr.BitrateKbps, qr.BitDepth, qr.SampleRate)
			if !MeetsQualityCutoff(tier, prof) {
				cnt += qr.Count
			}
		}
	}
	b.belowCutoffMu.Lock()
	b.belowCutoffCached = cnt
	b.belowCutoffCachedAt = time.Now()
	b.belowCutoffMu.Unlock()
	return cnt
}

func (b *StoreBackend) loadImportListsSilent(ctx context.Context) []ImportListRow {
	rows, err := b.ListImportLists(ctx)
	if err != nil {
		return nil
	}
	return rows
}

// ListImportLists implements ListImportLists.
func (b *StoreBackend) ListImportLists(ctx context.Context) ([]ImportListRow, error) {
	if b.st == nil || !b.st.HasDB() {
		return nil, nil
	}
	recs, err := b.st.State().ListImportLists(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ImportListRow, 0, len(recs))
	for _, rec := range recs {
		out = append(out, ImportListRow{
			ID:           rec.ID,
			Name:         rec.Name,
			Kind:         rec.Kind,
			Source:       rec.Source,
			Enabled:      rec.Enabled,
			LastSyncedAt: rec.LastSyncedAt,
			LastError:    rec.LastError,
		})
	}
	return out, nil
}

// AddImportList implements AddImportList.
func (b *StoreBackend) AddImportList(ctx context.Context, name, kind, source string) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("store unavailable")
	}
	name = strings.TrimSpace(name)
	kind = strings.ToLower(strings.TrimSpace(kind))
	source = strings.TrimSpace(source)
	if name == "" || source == "" {
		return fmt.Errorf("name and source are required")
	}
	switch kind {
	case "listenbrainz", "lastfm", "m3u":
	default:
		return fmt.Errorf("unsupported import list kind %q", kind)
	}
	b.invalidateSettingsCache()
	return b.st.State().AddImportList(ctx, name, kind, source)
}

// DeleteImportList implements DeleteImportList.
func (b *StoreBackend) DeleteImportList(ctx context.Context, id int64) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("store unavailable")
	}
	b.invalidateSettingsCache()
	return b.st.State().DeleteImportList(ctx, id)
}

// SyncImportListNow implements SyncImportListNow.
func (b *StoreBackend) SyncImportListNow(ctx context.Context, id int64) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("store unavailable")
	}
	rec, ok, err := b.st.State().GetImportList(ctx, id)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, store.ErrNotFound
	}
	list := worker.ImportList{
		ID:      rec.ID,
		Name:    rec.Name,
		Kind:    rec.Kind,
		Source:  rec.Source,
		BaseURL: b.loadDownloaderConfig(ctx).ListenBrainzURL,
		Enabled: rec.Enabled,
	}
	return worker.SyncImportList(ctx, b.st, b.queue, list, nil)
}

func (b *StoreBackend) applySlskdRefreshSnapshot(st slskd.ApplicationStatus, stErr error, shares slskd.SharesSummary, shErr error) {
	if b.health == nil {
		return
	}
	snap := b.health.Slskd()
	snap.Configured = true
	snap.CheckedAt = time.Now().UTC()
	if stErr != nil {
		snap.Reachable = false
		snap.Detail = stErr.Error()
		b.health.Set("slskd", false, stErr.Error())
	} else {
		snap.Reachable = true
		snap.Version = st.Version
		snap.ShareAutoRescan = st.ShareAutoRescan
		snap.ShareCacheRetention = st.ShareCacheRetention
		snap.UploadSlots = st.UploadSlots
		snap.UploadSpeedLimit = st.UploadSpeedLimit
		snap.UploadThrottled = st.UploadThrottled
		snap.Connecting = st.IsConnecting()
		snap.Disconnected = st.IsDisconnectedOrBanned()
		snap.BanReason = ""
		snap.Detail = st.ServerState
		if snap.Disconnected {
			snap.BanReason = "slskd: banned / disconnected from Soulseek"
			snap.Detail = snap.BanReason
		}
		b.health.Set("slskd", !snap.Disconnected, snap.Detail)
	}
	if shErr == nil {
		snap.SharesLoaded = true
		snap.ShareCount = shares.ShareCount
		snap.SharedDirs = shares.TotalDirs
		snap.SharedFiles = shares.TotalFiles
		snap.NotSharing = shares.IsNotSharing()
	}
	b.health.SetSlskd(snap)
}
