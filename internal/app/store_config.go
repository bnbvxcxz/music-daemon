package app

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

// SetSecretKey configures the 32-byte AES-256-GCM key used to encrypt/decrypt stored secrets.
func (b *StoreBackend) SetSecretKey(key []byte) {
	b.mu.Lock()
	b.secretKey = append([]byte(nil), key...)
	b.invalidateSettingsCache()
	b.mu.Unlock()
}

func (b *StoreBackend) secretKeyBytes() []byte {
	b.mu.RLock()
	key := b.secretKey
	b.mu.RUnlock()
	return key
}

// SetDownloaderConfig implements SetDownloaderConfig.
func (b *StoreBackend) SetDownloaderConfig(cfg DownloaderConfig) {
	b.mu.Lock()
	b.downloaderCfg = cfg
	b.invalidateSettingsCache()
	b.mu.Unlock()
}

// SetDirectoryConfig implements SetDirectoryConfig.
func (b *StoreBackend) SetDirectoryConfig(cfg DirectoryConfig) {
	b.mu.Lock()
	b.directoryCfg = cfg
	b.invalidateSettingsCache()
	b.mu.Unlock()
}

// SetOnDownloaderChange implements SetOnDownloaderChange.
func (b *StoreBackend) SetOnDownloaderChange(fn func(DownloaderConfig)) {
	b.mu.Lock()
	b.onDownloaderChange = fn
	b.mu.Unlock()
}

// SetOnDirectoryChange sets a callback invoked after directory configuration is saved.
func (b *StoreBackend) SetOnDirectoryChange(fn func(DirectoryConfig)) {
	b.mu.Lock()
	b.onDirectoryChange = fn
	b.mu.Unlock()
}

// SetOnCancelWanted sets a callback invoked when an active/queued wanted item is deleted or canceled.
func (b *StoreBackend) SetOnCancelWanted(fn func(int64)) {
	b.mu.Lock()
	b.onCancelWanted = fn
	b.mu.Unlock()
}

func (b *StoreBackend) loadDownloaderConfig(ctx context.Context) DownloaderConfig {
	return b.loadDownloaderConfigWithStates(ctx, nil)
}

func (b *StoreBackend) loadDownloaderConfigWithStates(ctx context.Context, preloaded map[string]string) DownloaderConfig {
	if b.st != nil && b.st.HasDB() {
		b.cfgCache.mu.Lock()
		if b.cfgCache.downloader.valid {
			cached := b.cfgCache.downloader.val
			b.cfgCache.mu.Unlock()
			return cached
		}
		b.cfgCache.mu.Unlock()
	}
	b.mu.RLock()
	cfg := b.downloaderCfg
	b.mu.RUnlock()
	saved, ok, _ := stateGet[DownloaderConfig](ctx, b, preloaded, store.StateKeyDownloaderConfig)
	if !ok {
		norm := NormalizeDownloaderConfig(cfg)
		if b.st != nil && b.st.HasDB() {
			b.cfgCache.mu.Lock()
			b.cfgCache.downloader.set(norm, time.Now())
			b.cfgCache.mu.Unlock()
		}
		return norm
	}
	b.decryptDownloaderSecrets(&saved)
	cfg = saved
	norm := NormalizeDownloaderConfig(cfg)
	if b.st != nil && b.st.HasDB() {
		b.cfgCache.mu.Lock()
		b.cfgCache.downloader.set(norm, time.Now())
		b.cfgCache.mu.Unlock()
	}
	return norm
}

func validateHTTPURLField(name, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid http or https URL", name)
	}
	return nil
}

// SaveDownloaderConfig implements SaveDownloaderConfig.
func (b *StoreBackend) SaveDownloaderConfig(ctx context.Context, cfg DownloaderConfig) error {
	b.mu.RLock()
	forbidden := []string{b.directoryCfg.MusicRoot, b.directoryCfg.StagingRoot, b.quarantineDir, b.UploadRoot(ctx)}
	b.mu.RUnlock()
	if strings.TrimSpace(cfg.YtdlpBin) != "" {
		validated, err := ytdlp.ValidateBinaryPath(cfg.YtdlpBin, forbidden...)
		if err != nil {
			return err
		}
		cfg.YtdlpBin = validated
	}
	if strings.TrimSpace(cfg.YtdlpCookies) != "" {
		validatedCookies, err := ytdlp.ValidateCookiesPath(cfg.YtdlpCookies, forbidden...)
		if err != nil {
			return err
		}
		cfg.YtdlpCookies = validatedCookies
	}
	for _, pair := range []struct {
		name string
		val  string
	}{
		{"slskd_url", cfg.SlskdURL},
		{"subsonic_url", cfg.SubsonicURL},
		{"listenbrainz_url", cfg.ListenBrainzURL},
	} {
		if err := validateHTTPURLField(pair.name, pair.val); err != nil {
			return err
		}
	}
	cfg = NormalizeDownloaderConfig(cfg)
	toSave := cfg
	if key := b.secretKeyBytes(); len(key) == 32 {
		var err error
		if toSave.SlskdAPIKey, err = store.EncryptSecret(key, toSave.SlskdAPIKey); err != nil {
			return fmt.Errorf("encrypt slskd api key: %w", err)
		}
		if toSave.AcoustIDAPIKey, err = store.EncryptSecret(key, toSave.AcoustIDAPIKey); err != nil {
			return fmt.Errorf("encrypt acoustid api key: %w", err)
		}
		if toSave.YtdlpCookies, err = store.EncryptSecret(key, toSave.YtdlpCookies); err != nil {
			return fmt.Errorf("encrypt ytdlp cookies: %w", err)
		}
		if toSave.SubsonicPass, err = store.EncryptSecret(key, toSave.SubsonicPass); err != nil {
			return fmt.Errorf("encrypt subsonic password: %w", err)
		}
	}
	if err := stateSet(ctx, b, store.StateKeyDownloaderConfig, toSave); err != nil {
		return err
	}
	if !cfg.IsSourceEnabled("slskd") && b.health != nil {
		b.health.SetSlskd(domain.SlskdHealthSnapshot{Configured: false})
	}
	b.mu.Lock()
	b.downloaderCfg = cfg
	cb := b.onDownloaderChange
	b.mu.Unlock()
	b.invalidateSettingsCache()
	if cb != nil {
		cb(cfg)
	}
	b.recordAudit(ctx, "settings_update", "downloaders", "updated downloader configuration")
	log.Printf("settings updated: downloaders (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

func (b *StoreBackend) decryptDownloaderSecrets(saved *DownloaderConfig) {
	key := b.secretKeyBytes()
	if len(key) != 32 {
		return
	}
	if dec, err := store.DecryptSecret(key, saved.SlskdAPIKey); err == nil {
		saved.SlskdAPIKey = dec
	}
	if dec, err := store.DecryptSecret(key, saved.AcoustIDAPIKey); err == nil {
		saved.AcoustIDAPIKey = dec
	}
	if dec, err := store.DecryptSecret(key, saved.YtdlpCookies); err == nil {
		saved.YtdlpCookies = dec
	}
	if dec, err := store.DecryptSecret(key, saved.SubsonicPass); err == nil {
		saved.SubsonicPass = dec
	}
}

func (b *StoreBackend) loadDirectoryConfig(ctx context.Context) DirectoryConfig {
	return b.loadDirectoryConfigWithStates(ctx, nil)
}

func (b *StoreBackend) loadDirectoryConfigWithStates(ctx context.Context, preloaded map[string]string) DirectoryConfig {
	if b.st != nil && b.st.HasDB() {
		b.cfgCache.mu.Lock()
		if b.cfgCache.directory.valid {
			cached := b.cfgCache.directory.val
			b.cfgCache.mu.Unlock()
			return cached
		}
		b.cfgCache.mu.Unlock()
	}
	b.mu.RLock()
	cfg := b.directoryCfg
	b.mu.RUnlock()
	saved, ok, _ := stateGet[DirectoryConfig](ctx, b, preloaded, store.StateKeyDirectoryConfig)
	if ok {
		if strings.TrimSpace(saved.MusicRoot) != "" {
			cfg.MusicRoot = saved.MusicRoot
		}
		if strings.TrimSpace(saved.StagingRoot) != "" {
			cfg.StagingRoot = saved.StagingRoot
		}
		cfg.ReadOnlyRoots = append([]string(nil), saved.ReadOnlyRoots...)
	}
	if b.guard != nil {
		wRoots, rRoots := b.guard.Roots()
		if cfg.MusicRoot == "" && len(wRoots) > 0 {
			cfg.MusicRoot = wRoots[0]
		}
		if cfg.StagingRoot == "" && len(wRoots) > 1 {
			cfg.StagingRoot = wRoots[1]
		}
		if !ok && len(cfg.ReadOnlyRoots) == 0 && len(rRoots) > 0 {
			cfg.ReadOnlyRoots = append([]string(nil), rRoots...)
		}
	}
	if b.st != nil && b.st.HasDB() {
		b.cfgCache.mu.Lock()
		b.cfgCache.directory.set(cfg, time.Now())
		b.cfgCache.mu.Unlock()
	}
	return cfg
}

// RootsWritableStatus implements RootsWritableStatus.
func (b *StoreBackend) RootsWritableStatus(ctx context.Context) (bool, string) {
	cfg := b.loadDirectoryConfig(ctx)
	if err := ValidateDirectoryConfig(cfg); err != nil {
		return false, strings.TrimPrefix(err.Error(), ErrInvalidDirectoryConfig.Error()+": ")
	}
	return true, ""
}

// SaveDirectoryConfig implements SaveDirectoryConfig.
func (b *StoreBackend) SaveDirectoryConfig(ctx context.Context, cfg DirectoryConfig) error {
	if err := ValidateDirectoryConfig(cfg); err != nil {
		return err
	}
	var writable []string
	if strings.TrimSpace(cfg.MusicRoot) != "" {
		writable = append(writable, strings.TrimSpace(cfg.MusicRoot))
	}
	if strings.TrimSpace(cfg.StagingRoot) != "" {
		writable = append(writable, strings.TrimSpace(cfg.StagingRoot))
	}
	if err := stateSet(ctx, b, store.StateKeyDirectoryConfig, cfg); err != nil {
		return err
	}
	b.mu.Lock()
	prevCfg := b.directoryCfg
	b.directoryCfg = cfg
	b.invalidateSettingsCache()
	if b.guard != nil {
		b.guard.SetRoots(writable, cfg.ReadOnlyRoots)
	}
	if b.scanner != nil && strings.TrimSpace(cfg.MusicRoot) != "" {
		b.scanner.SetRoots(scanner.RootConfig{
			WritableRoots: []string{strings.TrimSpace(cfg.MusicRoot)},
			ReadOnlyRoots: cfg.ReadOnlyRoots,
		})
	}
	cb := b.onDirectoryChange
	b.mu.Unlock()
	pruned := b.pruneTracksForRemovedRoots(ctx, prevCfg, cfg)
	if cb != nil {
		cb(cfg)
	}
	detail := fmt.Sprintf("music=%s staging=%s pruned=%d", cfg.MusicRoot, cfg.StagingRoot, pruned)
	b.recordAudit(ctx, "settings_update", "directories", detail)
	log.Printf("settings updated: directories old_music=%q new_music=%q old_staging=%q new_staging=%q pruned=%d (actor=%s)",
		prevCfg.MusicRoot, cfg.MusicRoot, prevCfg.StagingRoot, cfg.StagingRoot, pruned, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

func (b *StoreBackend) pruneTracksForRemovedRoots(ctx context.Context, prevCfg, newCfg DirectoryConfig) int64 {
	if b.st == nil || !b.st.HasDB() {
		return 0
	}
	newRoots := collectLibraryRoots(newCfg)
	if len(newRoots) == 0 {
		return 0
	}
	prevRoots := collectLibraryRoots(prevCfg)
	if !hasRemovedRoot(prevRoots, newRoots) {
		return 0
	}
	n, err := b.st.Tracks().PruneTracksOutsideRoots(ctx, newRoots)
	if err != nil {
		log.Printf("WARN prune removed-root tracks: %v", err)
		return 0
	}
	if n > 0 {
		log.Printf("WARN pruned %d track(s) outside updated library roots", n)
		if rErr := b.st.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
			log.Printf("WARN refresh summaries after root prune: %v", rErr)
		}
		b.InvalidateLibraryCache()
	}
	return n
}

func collectLibraryRoots(cfg DirectoryConfig) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		clean := filepath.Clean(raw)
		if clean == "." || clean == string(filepath.Separator) || seen[clean] {
			return
		}
		seen[clean] = true
		out = append(out, clean)
	}
	add(cfg.MusicRoot)
	for _, r := range cfg.ReadOnlyRoots {
		add(r)
	}
	return out
}

func hasRemovedRoot(prevRoots, newRoots []string) bool {
	if len(prevRoots) == 0 {
		return false
	}
	for _, pr := range prevRoots {
		covered := false
		for _, nr := range newRoots {
			if pr == nr || strings.HasPrefix(pr, nr+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			return true
		}
	}
	return false
}

// IsInitialSetupDone implements IsInitialSetupDone.
func (b *StoreBackend) IsInitialSetupDone(ctx context.Context) bool {
	if done, ok, _ := stateGet[bool](ctx, b, nil, "initial_setup_done"); ok && done {
		return true
	}
	return false
}

// MarkInitialSetupDone implements MarkInitialSetupDone.
func (b *StoreBackend) MarkInitialSetupDone(ctx context.Context) error {
	return stateSet(ctx, b, "initial_setup_done", true)
}

func (b *StoreBackend) prepareScanSnapshots(bgCtx context.Context, full bool) {
	if full {
		b.scanner.WithExistingTracks(nil)
		return
	}
	if !b.st.HasDB() {
		return
	}
	snapCtx, snapCancel := context.WithTimeout(bgCtx, 30*time.Second)
	snaps, sErr := b.st.Tracks().ListTrackFileSnapshots(snapCtx)
	snapCancel()
	if sErr == nil && len(snaps) > 0 {
		b.scanner.WithExistingTracks(snaps)
	}
}

// TriggerLibraryScan implements TriggerLibraryScan.
func (b *StoreBackend) TriggerLibraryScan(ctx context.Context) error {
	return b.triggerLibraryScan(ctx, false)
}

// TriggerFullLibraryScan forces a full tag re-read across all files, bypassing cached snapshots.
func (b *StoreBackend) TriggerFullLibraryScan(ctx context.Context) error {
	return b.triggerLibraryScan(ctx, true)
}

func (b *StoreBackend) triggerLibraryScan(ctx context.Context, full bool) error {
	if b.scanner == nil {
		return fmt.Errorf("library scanner is not configured")
	}
	b.diag.mu.Lock()
	if b.diag.scanRunning || b.diag.dupRunning {
		b.diag.mu.Unlock()
		return nil
	}
	b.diag.scanRunning = true
	b.diag.scanStage = "scanning"
	b.diag.scanDone = 0
	b.diag.scanTotal = 0
	b.diag.lastScanErr = ""
	b.diag.mu.Unlock()

	log.Printf("library scan started (full=%v)", full)
	b.goTracked(ctx, func(bgCtx context.Context) {
		defer func() {
			b.diag.mu.Lock()
			b.diag.scanRunning = false
			b.diag.scanStage = ""
			b.diag.mu.Unlock()
		}()
		b.scanner.LockScan()
		defer b.scanner.UnlockScan()
		b.prepareScanSnapshots(bgCtx, full)
		const scanBatchSize = 300
		dirtyCount := 0
		res, err := b.scanner.ScanProgressive(bgCtx, scanBatchSize, func(scanCtx context.Context, batch []scanner.ScannedTrack) error {
			b.diag.mu.Lock()
			b.diag.scanDone += len(batch)
			b.diag.mu.Unlock()
			return b.persistScanBatch(scanCtx, batch, &dirtyCount)
		})
		if err == nil && b.st.HasDB() {
			b.diag.mu.Lock()
			b.diag.scanStage = "finalizing"
			b.diag.mu.Unlock()
			err = b.finalizeLibraryScan(bgCtx, res, dirtyCount)
		}
		b.diag.mu.Lock()
		if err == nil {
			b.diag.dup.set(dupSnapshot{
				groups: append([]scanner.DuplicateGroup(nil), res.Duplicates...),
				cross:  append([]scanner.DuplicateGroup(nil), res.CrossReleaseDuplicates...),
			}, time.Now())
		}
		b.diag.mu.Unlock()
		if err == nil {
			b.InvalidateCatalogCaches()
		}

		b.diag.mu.Lock()
		b.diag.lastScanAt = time.Now().UTC()
		if err != nil {
			b.diag.lastScanErr = err.Error()
			log.Printf("ERROR library scan failed: %v", err)
		} else {
			for i, se := range res.Errors {
				if i < 10 {
					log.Printf("WARN scan file %s: %v", se.Path, se.Err)
				}
			}
			log.Printf("library scan finished: %d tracks indexed, %d duplicate groups, %d non-audio skipped, %d file errors",
				len(res.Tracks), len(res.Duplicates), res.SkippedNonAudio, len(res.Errors))
		}
		b.diag.mu.Unlock()
	})
	return nil
}

func (b *StoreBackend) persistScanBatch(scanCtx context.Context, batch []scanner.ScannedTrack, dirtyCount *int) error {
	if !b.st.HasDB() || len(batch) == 0 {
		return nil
	}
	for _, tr := range batch {
		if !tr.FromSnapshot {
			*dirtyCount++
		}
	}
	batchCtx, batchCancel := context.WithTimeout(scanCtx, 60*time.Second)
	defer batchCancel()
	return b.st.InTx(batchCtx, "persist scan batch", func(txSt *store.Store) error {
		if pErr := scanner.PersistTracks(batchCtx, txSt, batch); pErr != nil {
			return pErr
		}
		if mErr := scanner.PersistTrackMeta(batchCtx, txSt, batch); mErr != nil {
			log.Printf("WARN persist scanned track meta: %v", mErr)
		}
		return nil
	})
}

func (b *StoreBackend) finalizeLibraryScan(bgCtx context.Context, res scanner.ScanResult, dirtyCount int) error {
	finCtx, finCancel := context.WithTimeout(bgCtx, 90*time.Second)
	defer finCancel()
	rc := b.scanner.Roots()
	allRoots := append(append([]string(nil), rc.WritableRoots...), rc.ReadOnlyRoots...)
	healthyRoots := scanner.FilterHealthyRoots(allRoots, res.Errors)
	skipPrefixes := scanner.ErroredSubdirPrefixes(res.Errors)
	var prunedCount int64
	if len(healthyRoots) > 0 {
		var err error
		prunedCount, err = scanner.PruneMissingTracksForRootsExcluding(finCtx, b.st, healthyRoots, res.Tracks, skipPrefixes)
		if err != nil {
			return err
		}
		if len(healthyRoots) == len(allRoots) {
			if outside, oErr := b.st.Tracks().PruneTracksOutsideRoots(finCtx, healthyRoots); oErr == nil {
				prunedCount += outside
			} else {
				log.Printf("WARN prune outside roots: %v", oErr)
			}
		}
	}
	if err := scanner.UpdateScannedAlbumCoverPresence(finCtx, b.st, res.Tracks); err != nil {
		log.Printf("WARN update album cover presence: %v", err)
	}
	if dirtyCount > 0 || prunedCount > 0 {
		if err := b.st.Tracks().RefreshLibrarySummaries(finCtx); err != nil {
			log.Printf("WARN refresh library summaries: %v", err)
		}
	}
	if dirtyCount > 100 {
		_ = b.st.Tracks().AnalyzeLibraryTables(finCtx)
	}
	_, _ = b.st.EntityCache().Prune(finCtx, map[store.EntityCacheKind]time.Duration{
		store.EntityCacheKindArtist:       artistEntityCacheTTL,
		store.EntityCacheKindArtistRGs:    artistEntityCacheTTL,
		store.EntityCacheKindReleaseGroup: rgEntityCacheTTL,
		store.EntityCacheKindRelease:      releaseEntityCacheTTL,
	}, artistEntityCacheTTL)
	_, _ = b.st.Wanted().ReconcileWantedWithLibrary(finCtx)
	if len(res.Tracks) > 0 {
		b.triggerSubsonicScan(finCtx)
	}
	return nil
}
