package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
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
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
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
			store.StateKeyPathRules,
			store.StateKeyDefaultRule,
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
	b.cfgCache.mu.Lock()
	if sv, ok := b.cfgCache.settings.get(settingsCacheTTL, time.Now()); ok {
		b.cfgCache.mu.Unlock()
		b.refreshLiveSettingsFields(&sv)
		return sv, nil
	}
	b.cfgCache.mu.Unlock()

	states, belowCutoff, importLists := b.preloadSettingsInputs(ctx)

	if r, found, err := stateGet[tagger.PathRulesConfig](ctx, b, states, store.StateKeyPathRules); err == nil && found {
		b.mu.Lock()
		b.pathRules = r
		b.mu.Unlock()
	}
	if dr, found, err := stateGet[domain.MonitoringRule](ctx, b, states, store.StateKeyDefaultRule); err == nil && found {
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
	b.cfgCache.mu.Lock()
	b.cfgCache.settings.set(sv, time.Now())
	b.cfgCache.mu.Unlock()
	return sv, nil
}

// SaveExtendedSettings implements SaveExtendedSettings.
func (b *StoreBackend) SaveExtendedSettings(ctx context.Context, sleepCfg worker.SleepConfig, hygieneCfg worker.HygieneConfig, prefs worker.ReleasePreferences) error {
	if webhook := strings.TrimSpace(sleepCfg.WebhookURL); webhook != "" {
		if _, err := httpclient.ValidateExternalURL(webhook); err != nil {
			return fmt.Errorf("invalid webhook URL: %w", err)
		}
		sleepCfg.WebhookURL = webhook
	}
	if err := errors.Join(
		stateSet(ctx, b, store.StateKeySleepConfig, sleepCfg),
		stateSet(ctx, b, store.StateKeyHygieneConfig, hygieneCfg),
		stateSet(ctx, b, store.StateKeyReleasePrefs, prefs),
	); err != nil {
		return err
	}
	b.mu.Lock()
	b.hygiene = hygieneCfg
	b.releasePrefs = prefs
	b.mu.Unlock()
	if b.scheduler != nil {
		b.scheduler.UpdateConfig(sleepCfg)
	}
	b.invalidateSettingsCache()
	b.recordAudit(ctx, "settings_update", "extended", "updated sleep/hygiene/release preferences")
	return nil
}

// TriggerReplayGainPass enqueues an idempotent manual ReplayGain tagging pass.
func (b *StoreBackend) TriggerReplayGainPass(ctx context.Context) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	if b.tagBackend == nil {
		return 0, fmt.Errorf("tagger unavailable")
	}
	if b.queue == nil {
		return 0, fmt.Errorf("job queue is not configured")
	}
	payload := worker.ReplayGainPassPayload{Source: "manual"}
	if _, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindReplayGainPass, payload, "source", "manual", time.Now().UTC()); err != nil {
		return 0, fmt.Errorf("enqueue replaygain pass: %w", err)
	}
	return 0, nil
}

// RunReplayGainPass executes a ReplayGain tagging pass directly for worker jobs.
func (b *StoreBackend) RunReplayGainPass(ctx context.Context) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	if b.tagBackend == nil {
		return fmt.Errorf("tagger unavailable")
	}
	n, err := worker.RunReplayGainPass(ctx, b.st, b.tagBackend, b.guard)
	if err == nil && n > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return err
}

// ToggleSleepMode implements ToggleSleepMode.
func (b *StoreBackend) ToggleSleepMode(ctx context.Context, manualSleep bool) error {
	if b.scheduler != nil {
		cfg := b.scheduler.Config()
		cfg.ManualSleep = manualSleep
		if err := stateSet(ctx, b, store.StateKeySleepConfig, cfg); err != nil {
			return err
		}
		b.scheduler.SetManualSleep(manualSleep)
	}
	b.invalidateSettingsCache()
	b.recordAudit(ctx, "sleep_toggle", "scheduler", fmt.Sprintf("manual_sleep=%t", manualSleep))
	return nil
}

// GetCoverArtConfig implements GetCoverArtConfig.
func (b *StoreBackend) GetCoverArtConfig(ctx context.Context) coverart.Config {
	return b.getCoverArtConfigWithStates(ctx, nil)
}

func (b *StoreBackend) getCoverArtConfigWithStates(ctx context.Context, preloaded map[string]string) coverart.Config {
	b.cfgCache.mu.Lock()
	if b.cfgCache.coverArt.valid {
		cfg := b.cfgCache.coverArt.val
		b.cfgCache.mu.Unlock()
		return cfg
	}
	b.cfgCache.mu.Unlock()

	b.mu.RLock()
	base := b.coverArtCfg
	b.mu.RUnlock()
	cfg := coverart.NormalizeConfig(base)
	if stored, ok, _ := stateGet[coverart.Config](ctx, b, preloaded, store.StateKeyCoverArtConfig); ok {
		b.decryptCoverArtConfig(&stored)
		cfg = coverart.NormalizeConfig(stored)
	}
	b.cfgCache.mu.Lock()
	b.cfgCache.coverArt.set(cfg, time.Now())
	b.cfgCache.mu.Unlock()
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
		var err error
		if toSave.FanartTVAPIKey, err = store.EncryptSecret(key, toSave.FanartTVAPIKey); err != nil {
			return fmt.Errorf("encrypt fanart api key: %w", err)
		}
		if toSave.DeezerARL, err = store.EncryptSecret(key, toSave.DeezerARL); err != nil {
			return fmt.Errorf("encrypt deezer arl: %w", err)
		}
	}
	if err := stateSet(ctx, b, store.StateKeyCoverArtConfig, toSave); err != nil {
		return err
	}
	b.recordAudit(ctx, "settings_update", "cover_art", "updated cover art providers")
	log.Printf("settings updated: cover_art (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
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
	if err := stateSet(ctx, b, store.StateKeyLyricsConfig, cfg); err != nil {
		return err
	}
	b.recordAudit(ctx, "settings_update", "lyrics", "updated lyrics providers")
	log.Printf("settings updated: lyrics (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

// TestConnections implements TestConnections.
func (b *StoreBackend) TestConnections(ctx context.Context) []HealthCheckItem {
	sv, _ := b.GetSettings(ctx)
	checks := append([]HealthCheckItem(nil), sv.Health...)
	dc := b.loadDownloaderConfig(ctx)
	probe := func(name, rawURL, hdrKey, hdrVal string, safe bool) {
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
		cli := httpclient.NewClient(2 * time.Second)
		if safe {
			cli = httpclient.NewSafeClient(2 * time.Second)
		}
		resp, err := cli.Do(req)
		if err != nil {
			checks = append(checks, HealthCheckItem{Name: name, OK: false, Detail: err.Error()})
			return
		}
		_ = resp.Body.Close()
		ok := resp.StatusCode >= 200 && resp.StatusCode < 500
		checks = append(checks, HealthCheckItem{Name: name, OK: ok, Detail: fmt.Sprintf("HTTP %d", resp.StatusCode)})
	}
	if strings.TrimSpace(dc.SlskdURL) != "" {
		probe("service:slskd", strings.TrimRight(dc.SlskdURL, "/")+"/api/v0/application", "X-API-Key", dc.SlskdAPIKey, false)
	} else {
		probe("service:slskd", "", "", "", false)
	}
	b.mu.RLock()
	forbidden := []string{b.directoryCfg.MusicRoot, b.directoryCfg.StagingRoot, b.quarantineDir}
	b.mu.RUnlock()
	ytBin, ytErr := ytdlp.ValidateBinaryPath(dc.YtdlpBin, forbidden...)
	if ytErr != nil {
		checks = append(checks, HealthCheckItem{Name: "service:ytdlp", OK: false, Detail: ytErr.Error()})
	} else if _, lpErr := exec.LookPath(ytBin); lpErr != nil {
		checks = append(checks, HealthCheckItem{Name: "service:ytdlp", OK: false, Detail: lpErr.Error()})
	} else {
		checks = append(checks, HealthCheckItem{Name: "service:ytdlp", OK: true, Detail: "binary found (" + ytBin + ")"})
	}
	if strings.TrimSpace(dc.SubsonicURL) != "" {
		checks = append(checks, probeSubsonicHealth(ctx, dc))
	} else {
		probe("service:opensubsonic", "", "", "", false)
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
	probe("service:listenbrainz", lbBase+"/1/stats/sitewide/artists?count=1", "", "", true)
	probe("service:musicbrainz", "https://musicbrainz.org/ws/2/", "", "", true)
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
	ytdlpBin, ytErr := ytdlp.ValidateBinaryPath(ytdlpBin, musicRoot, stagingRoot, quarantineDir)
	if ytErr != nil {
		ytdlpBin = ""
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
	b.diag.mu.RLock()
	if snap, ok := b.diag.binDiag.get(binDiagTTL, time.Now()); ok && len(snap.infos) > 0 && snap.ytdlp == ytdlpBin {
		out := append([]BinaryVersionInfo(nil), snap.infos...)
		b.diag.mu.RUnlock()
		return out
	}
	b.diag.mu.RUnlock()

	v, _, _ := b.lib.healthSF.Do("binaries:"+ytdlpBin, func() (any, error) {
		b.diag.mu.RLock()
		if snap, ok := b.diag.binDiag.get(binDiagTTL, time.Now()); ok && len(snap.infos) > 0 && snap.ytdlp == ytdlpBin {
			out := append([]BinaryVersionInfo(nil), snap.infos...)
			b.diag.mu.RUnlock()
			return out, nil
		}
		b.diag.mu.RUnlock()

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
				if name == "" {
					out[idx] = BinaryVersionInfo{Name: "yt-dlp", Available: false}
					return
				}
				out[idx] = probeBinaryVersion(ctx, name, arg)
			}(i, sp.name, sp.arg)
		}
		wg.Wait()

		b.diag.mu.Lock()
		b.diag.binDiag.set(binDiagSnapshot{
			infos: append([]BinaryVersionInfo(nil), out...),
			ytdlp: ytdlpBin,
		}, time.Now())
		b.diag.mu.Unlock()
		return out, nil
	})
	out, _ := v.([]BinaryVersionInfo)
	return out
}

func (b *StoreBackend) cachedBelowCutoffCount(ctx context.Context) int {
	const cutoffCountTTL = 30 * time.Second
	b.lib.mu.RLock()
	if c, ok := b.lib.belowCutoff.get(cutoffCountTTL, time.Now()); ok {
		b.lib.mu.RUnlock()
		return c
	}
	b.lib.mu.RUnlock()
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
	b.lib.mu.Lock()
	b.lib.belowCutoff.set(cnt, time.Now())
	b.lib.mu.Unlock()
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

// SyncImportListNow verifies the import list exists and enqueues an idempotent import_list_sync job.
func (b *StoreBackend) SyncImportListNow(ctx context.Context, id int64) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("store unavailable")
	}
	if b.queue == nil {
		return 0, fmt.Errorf("job queue is not configured")
	}
	_, ok, err := b.st.State().GetImportList(ctx, id)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, store.ErrNotFound
	}
	payload := worker.ImportListSyncPayload{ListID: id, Source: "manual"}
	if _, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindImportListSync, payload, "list_id", strconv.FormatInt(id, 10), time.Now().UTC()); err != nil {
		return 0, fmt.Errorf("enqueue import list sync: %w", err)
	}
	return 0, nil
}

// RunImportListSync executes a single import-list sync directly for worker jobs.
func (b *StoreBackend) RunImportListSync(ctx context.Context, id int64) (int, error) {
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

// ImportDefaults stores the /import Defaults Strip settings in daemon_state so
// desktop and mobile browsers share the same preferences.
type ImportDefaults struct {
	AutoImport bool   `json:"auto_import"`
	Duplicates string `json:"duplicates"`  // "skip" | "replace" | "edition"
	CoverArt   string `json:"cover_art"`   // "mb" | "local"
	TargetRoot string `json:"target_root"` // "promote" | "staging"
}

// NormalizeImportDefaults fills missing or invalid fields with safe defaults.
func NormalizeImportDefaults(d ImportDefaults) ImportDefaults {
	switch strings.ToLower(strings.TrimSpace(d.Duplicates)) {
	case "replace":
		d.Duplicates = "replace"
	case "edition":
		d.Duplicates = "edition"
	default:
		d.Duplicates = "skip"
	}
	switch strings.ToLower(strings.TrimSpace(d.CoverArt)) {
	case "local":
		d.CoverArt = "local"
	default:
		d.CoverArt = "mb"
	}
	switch strings.ToLower(strings.TrimSpace(d.TargetRoot)) {
	case "staging":
		d.TargetRoot = "staging"
	default:
		d.TargetRoot = "promote"
	}
	return d
}

// GetImportDefaults returns the persisted /import Defaults Strip settings, or
// graceful defaults when unset or when no database is attached.
func (b *StoreBackend) GetImportDefaults(ctx context.Context) ImportDefaults {
	var d ImportDefaults
	if b.st != nil && b.st.HasDB() {
		_, _ = b.st.State().GetJSON(ctx, store.StateKeyImportDefaults, &d)
	}
	return NormalizeImportDefaults(d)
}

// SaveImportDefaults normalizes and persists /import Defaults Strip settings
// in daemon_state.
func (b *StoreBackend) SaveImportDefaults(ctx context.Context, d ImportDefaults) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	return b.st.State().SetJSON(ctx, store.StateKeyImportDefaults, NormalizeImportDefaults(d))
}
