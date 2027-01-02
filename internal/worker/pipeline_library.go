package worker

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// ErrRootsNotWritable indicates that music_root or staging_root is missing, unmounted, or not writable.
var ErrRootsNotWritable = errors.New("roots not writable")

func (w *Worker) acquisitionRootsWritable() (bool, string) {
	musicRoot, stagingRoot, _ := w.dirs()
	if strings.TrimSpace(musicRoot) == "" || strings.TrimSpace(stagingRoot) == "" {
		return false, "music_root and staging_root must be configured"
	}
	return w.checkWritableRootList([]string{musicRoot, stagingRoot})
}

func (w *Worker) rootsWritable() (bool, string) {
	var roots []string
	if w.guard != nil {
		roots = append(roots, w.guard.WritableRoots...)
	}
	if len(roots) == 0 {
		musicRoot, stagingRoot, _ := w.dirs()
		if strings.TrimSpace(musicRoot) == "" || strings.TrimSpace(stagingRoot) == "" {
			return false, "music_root and staging_root must be configured"
		}
		roots = []string{musicRoot, stagingRoot}
	}
	return w.checkWritableRootList(roots)
}

func (w *Worker) checkWritableRootList(roots []string) (bool, string) {
	seen := make(map[string]bool, len(roots))
	for _, r := range roots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if seen[clean] {
			continue
		}
		seen[clean] = true
		if w.guard != nil {
			if ro, _ := w.guard.IsReadOnlyPath(clean); ro {
				return false, fmt.Sprintf("root %q is configured as read-only", clean)
			}
		}
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			return false, fmt.Sprintf("root %q is missing or not a directory", clean)
		}
		f, err := tagger.CreateTempFile(clean, ".md-perm-")
		if err != nil {
			return false, fmt.Sprintf("root %q is not writable: %v", clean, err)
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
	}
	return true, ""
}

func (w *Worker) hasReadableRoots() bool {
	if w.guard != nil {
		for _, r := range append(append([]string(nil), w.guard.WritableRoots...), w.guard.ReadOnlyRoots...) {
			if strings.TrimSpace(r) == "" {
				continue
			}
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				return true
			}
		}
	}
	if w.scanner != nil {
		rc := w.scanner.Roots()
		for _, r := range append(append([]string(nil), rc.WritableRoots...), rc.ReadOnlyRoots...) {
			if strings.TrimSpace(r) == "" {
				continue
			}
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				return true
			}
		}
	}
	return false
}

func (w *Worker) isUpgradePolicyEnabled(ctx context.Context) bool {
	if w.st == nil || !w.st.HasDB() {
		return false
	}
	var pol struct {
		Enabled bool `json:"enabled"`
	}
	ok, err := w.st.State().GetJSON(ctx, "upgrade_policy", &pol)
	return err == nil && ok && pol.Enabled
}

func (w *Worker) handleUpgradePass(ctx context.Context) error {
	w.mu.RLock()
	fn := w.upgradePassFn
	w.mu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

func (w *Worker) handleLibraryScan(ctx context.Context) error {
	return w.handleLibraryScanMode(ctx, false)
}

func (w *Worker) handleLibraryScanMode(ctx context.Context, full bool) error {
	if ok, reason := w.rootsWritable(); !ok && !w.hasReadableRoots() {
		return fmt.Errorf("worker paused: %s", reason)
	}
	if w.scanner == nil {
		return fmt.Errorf("scanner is nil")
	}
	if full {
		log.Printf("worker library_scan started (full=true)")
	} else {
		domain.Debugf("worker library_scan started (full=false)")
	}
	w.scanner.LockScan()
	defer w.scanner.UnlockScan()
	w.cleanupOrphanedTempRoots(ctx, 10*time.Minute)
	if full {
		w.scanner.WithExistingTracks(nil)
	} else if w.st.HasDB() {
		if snaps, sErr := w.st.Tracks().ListTrackFileSnapshots(ctx); sErr == nil && len(snaps) > 0 {
			w.scanner.WithExistingTracks(snaps)
		}
	}
	res, err := w.scanner.Scan(ctx)
	if err != nil {
		return err
	}
	for i, se := range res.Errors {
		if i < 10 {
			log.Printf("WARN scan file %s: %v", se.Path, se.Err)
		}
	}
	changed := 0
	for _, tr := range res.Tracks {
		if !tr.FromSnapshot {
			changed++
		}
	}
	var pruned int64
	var reconciled int64
	if w.st.HasDB() {
		var pErr error
		pruned, reconciled, pErr = w.persistWorkerScanResult(ctx, res, changed)
		if pErr != nil {
			return pErr
		}
	}
	if full || changed > 0 || pruned > 0 || len(res.Errors) > 0 || reconciled > 0 {
		log.Printf("worker library_scan indexed %d tracks (%d changed, %d pruned, %d duplicates, %d file errors)",
			len(res.Tracks), changed, pruned, len(res.Duplicates), len(res.Errors))
	} else {
		domain.Debugf("worker library_scan idle: %d tracks unchanged (%d duplicates)", len(res.Tracks), len(res.Duplicates))
	}
	return nil
}

func (w *Worker) persistWorkerScanResult(ctx context.Context, res scanner.ScanResult, changed int) (int64, int64, error) {
	if err := scanner.PersistTracks(ctx, w.st, res.Tracks); err != nil {
		return 0, 0, err
	}
	rc := w.scanner.Roots()
	allRoots := append(append([]string(nil), rc.WritableRoots...), rc.ReadOnlyRoots...)
	healthyRoots := scanner.FilterHealthyRoots(allRoots, res.Errors)
	skipPrefixes := scanner.ErroredSubdirPrefixes(res.Errors)
	var pruned int64
	if len(healthyRoots) > 0 {
		var pErr error
		pruned, pErr = scanner.PruneMissingTracksForRootsExcluding(ctx, w.st, healthyRoots, res.Tracks, skipPrefixes)
		if pErr != nil {
			log.Printf("WARN prune missing tracks: %v", pErr)
		}
		if len(healthyRoots) == len(allRoots) {
			if outside, oErr := w.st.Tracks().PruneTracksOutsideRoots(ctx, healthyRoots); oErr != nil {
				log.Printf("WARN prune tracks outside roots: %v", oErr)
			} else {
				pruned += outside
			}
		}
	}
	if mErr := scanner.PersistTrackMeta(ctx, w.st, res.Tracks); mErr != nil {
		log.Printf("WARN persist scanned track meta: %v", mErr)
	}
	if err := scanner.UpdateScannedAlbumCoverPresence(ctx, w.st, res.Tracks); err != nil {
		log.Printf("WARN update album cover presence: %v", err)
	}
	if changed > 0 || pruned > 0 {
		if err := w.st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
			log.Printf("WARN refresh library summaries: %v", err)
		}
	}
	if len(res.Tracks) > 500 {
		if aErr := w.st.Tracks().AnalyzeLibraryTables(ctx); aErr != nil {
			log.Printf("WARN analyze library tables: %v", aErr)
		}
	}
	reconciled, rErr := w.st.Wanted().ReconcileWantedWithLibrary(ctx)
	if rErr != nil {
		log.Printf("WARN reconcile wanted items: %v", rErr)
	} else if reconciled > 0 {
		log.Printf("worker library_scan reconciled %d wanted item(s) to imported", reconciled)
	}
	w.precomputeHealthCountsCache(ctx)
	return pruned, reconciled, nil
}

func (w *Worker) precomputeHealthCountsCache(ctx context.Context) {
	if w.st == nil || !w.st.HasDB() {
		return
	}
	tr := w.st.Tracks()
	corrupt, err0 := tr.CountTracksWithZeroDuration(ctx)
	missingTags, err1 := tr.CountTracksWithMissingTags(ctx)
	missingMBIDs, err2 := tr.CountTracksMissingReleaseMBID(ctx)
	missingCovers, err3 := tr.CountAlbumsMissingCover(ctx)
	if err0 != nil || err1 != nil || err2 != nil || err3 != nil {
		return
	}
	_ = w.st.State().SetJSON(ctx, store.StateKeyHealthCounts, map[string]any{
		"seq":            w.st.LibrarySeq(),
		"corrupt":        corrupt,
		"missing_tags":   missingTags,
		"missing_mbids":  missingMBIDs,
		"missing_covers": missingCovers,
		"updated_at":     time.Now().UTC().Format(time.RFC3339),
	})
}

func (w *Worker) cleanupOrphanedTempRoots(ctx context.Context, maxAge time.Duration) {
	if w.guard == nil {
		return
	}
	writable, _ := w.guard.Roots()
	candidates := append([]string(nil), writable...)
	if qd := strings.TrimSpace(w.cfg.QuarantineDir); qd != "" {
		candidates = append(candidates, qd)
	}
	seen := make(map[string]bool)
	for _, root := range candidates {
		cleaned := filepath.Clean(strings.TrimSpace(root))
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		if n, err := tagger.CleanupOrphanedTempFiles(ctx, cleaned, maxAge, w.guard); err != nil {
			log.Printf("WARN temp cleanup %s: %v", cleaned, err)
		} else if n > 0 {
			log.Printf("worker cleaned/reconciled %d orphaned temp artifact(s) under %s", n, cleaned)
		}
	}
}

func (w *Worker) handleLyricsBackfill(ctx context.Context, p LyricsBackfillPayload) error {
	if ok, reason := w.rootsWritable(); !ok {
		return fmt.Errorf("worker paused: %s", reason)
	}
	if w.lyrics == nil {
		return fmt.Errorf("lyrics service is nil")
	}
	if !w.st.HasDB() {
		return nil
	}

	hyg := w.loadHygieneConfig(ctx)
	mode := strings.ToLower(strings.TrimSpace(hyg.LyricsMode))
	if mode == "" {
		mode = "sidecar"
	}
	if w.st.HasDB() {
		var lyrCfg lyrics.Config
		if ok, _ := w.st.State().GetJSON(ctx, store.StateKeyLyricsConfig, &lyrCfg); ok {
			w.lyrics.SetProviderConfig(lyrCfg)
		}
	}

	tracks, err := w.loadTracksForLyrics(ctx, p)
	if err != nil {
		return err
	}
	modified := false
	for _, tr := range tracks {
		res, err := w.lyrics.ProcessTrack(ctx, tr)
		if err != nil {
			if errors.Is(err, lyrics.ErrAllProvidersUnavailable) {
				log.Printf("WARN lyrics_backfill paused early: %v", err)
				break
			}
			continue
		}
		if w.maybeEmbedTrackLyrics(ctx, mode, tr, &res) {
			modified = true
		}
		if res.WroteSidecar {
			modified = true
		}
		_ = lyrics.RecordStatus(ctx, w.st, res)
	}
	if modified {
		_, _, sub := w.liveClients()
		if sub != nil {
			sub.TriggerScan()
		}
	}
	return nil
}

func (w *Worker) maybeEmbedTrackLyrics(ctx context.Context, mode string, tr lyrics.TrackInput, res *lyrics.BackfillResult) bool {
	if (mode != "embed" && mode != "both") || tr.ReadOnly || w.tagger == nil {
		return false
	}
	if res.Status != domain.LyricStatusSynced && res.Status != domain.LyricStatusPlain {
		return false
	}
	raw, rErr := os.ReadFile(res.SidecarPath)
	if rErr != nil || len(raw) == 0 {
		return false
	}
	lyrText := string(raw)
	unlockAlbum := w.lockAlbumDir(filepath.Dir(tr.Path))
	defer unlockAlbum()
	if _, tagErr := w.tagger.ApplyTags(ctx, tr.Path, tagger.TagPatch{Lyrics: &lyrText}, tagger.ApplyOptions{}); tagErr != nil {
		return false
	}
	if w.st != nil && w.st.HasDB() {
		if info, sErr := os.Stat(tr.Path); sErr == nil {
			_ = w.st.Tracks().UpdateTrackFileSnapshot(ctx, tr.Path, info.Size(), info.ModTime().UnixNano())
		}
	}
	if mode == "embed" && res.WroteSidecar && w.guard != nil {
		if resolvedSidecar, gErr := w.guard.AssertWritablePath(res.SidecarPath); gErr == nil {
			_ = os.Remove(resolvedSidecar)
			res.WroteSidecar = false
		}
	}
	return true
}

func (w *Worker) loadTracksForLyrics(ctx context.Context, p LyricsBackfillPayload) ([]lyrics.TrackInput, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = 100
	}
	var rows []store.LibraryTrackRow
	var err error
	if len(p.Paths) > 0 {
		rows, err = w.st.Tracks().ListTracksByPaths(ctx, p.Paths)
	} else {
		rows, err = w.st.Tracks().ListTracksNeedingLyrics(ctx, 7*24*time.Hour, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]lyrics.TrackInput, 0, len(rows))
	for _, r := range rows {
		out = append(out, lyrics.TrackInput{
			Path:           r.Path,
			Artist:         r.ArtistCredit,
			Title:          r.TrackTitle,
			Album:          r.AlbumTitle,
			DurationMS:     r.DurationMS,
			ReadOnly:       r.ReadOnly,
			LyricStatus:    domain.LyricStatus(r.LyricStatus),
			LyricCheckedAt: r.LyricCheckedAt,
		})
	}
	return out, nil
}

const (
	auditTrashRetention = 30 * 24 * time.Hour
	uploadTempRetention = 48 * time.Hour
)

// SweepAuditTrashAndUploads prunes .md_audit_trash backups older than 30 days or already
// reverted, and removes completed/abandoned upload session temp folders older than 48 hours.
func (w *Worker) SweepAuditTrashAndUploads(ctx context.Context, now time.Time) (int, int) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	trashRemoved, uploadsRemoved := 0, 0
	if ok, _ := w.rootsWritable(); ok {
		_, stagingRoot, quarantineDir := w.dirs()
		reverted := w.loadRevertedBackupSet(ctx)
		trashRemoved = w.sweepAuditTrashDir(now, AuditTrashDir(stagingRoot, w.guard), reverted)
		if trimmed := strings.TrimSpace(stagingRoot); trimmed != "" {
			cleanStage := filepath.Clean(trimmed)
			uploadsRemoved = w.sweepUploadTempsDir(now, filepath.Join(cleanStage, ".uploads"))
			sweepCacheDirByAgeAndBytes(now, filepath.Join(cleanStage, ".cover-cache"), 14*24*time.Hour, 256<<20, w.guard)
			sweepCacheDirByAgeAndBytes(now, filepath.Join(cleanStage, ".spectrogram-cache"), 14*24*time.Hour, 128<<20, w.guard)
		}
		if qd := strings.TrimSpace(quarantineDir); qd != "" {
			sweepCacheDirByAgeAndBytes(now, filepath.Clean(qd), 30*24*time.Hour, 2<<30, w.guard)
		}
	}
	if w.st.HasDB() {
		w.pruneDBTables(ctx, now)
	}
	return trashRemoved, uploadsRemoved
}

func (w *Worker) pruneDBTables(ctx context.Context, now time.Time) {
	if !w.st.HasDB() {
		return
	}
	if _, err := w.st.Audit().PruneOld(ctx, 90*24*time.Hour, 500); err != nil {
		log.Printf("WARN prune audit_log: %v", err)
	}
	if _, err := w.st.Jobs().PruneCompleted(ctx, 14*24*time.Hour); err != nil {
		log.Printf("WARN prune completed jobs: %v", err)
	}
	if _, err := w.st.Wanted().DeletePrunedHistory(ctx); err != nil {
		log.Printf("WARN delete pruned wanted history: %v", err)
	}
	if _, err := w.st.Wanted().PruneCompletedHistory(ctx, 90*24*time.Hour, 500); err != nil {
		log.Printf("WARN prune wanted history: %v", err)
	}
	if _, err := w.st.Wanted().PruneExpiredRejectedSources(ctx, now); err != nil {
		log.Printf("WARN prune rejected_sources: %v", err)
	}
	if _, err := w.st.Wanted().PruneExpiredPeerCooldowns(ctx, now); err != nil {
		log.Printf("WARN prune peer cooldowns: %v", err)
	}
	if _, err := w.st.Wanted().PruneOldSlskdTransferHistory(ctx, 90*24*time.Hour); err != nil {
		log.Printf("WARN prune slskd_transfer_history: %v", err)
	}
	if _, err := w.st.Wanted().PruneExpiredMetadataRefreshLeases(ctx, now); err != nil {
		log.Printf("WARN prune metadata_refresh_leases: %v", err)
	}
	if _, err := w.st.EntityCache().Prune(ctx, map[store.EntityCacheKind]time.Duration{
		store.EntityCacheKindArtist:       7 * 24 * time.Hour,
		store.EntityCacheKindArtistRGs:    artistReleaseGroupsCacheTTL,
		store.EntityCacheKindReleaseGroup: 7 * 24 * time.Hour,
		store.EntityCacheKindRelease:      30 * 24 * time.Hour,
		store.EntityCacheKindCAAMissing:   7 * 24 * time.Hour,
		store.EntityCacheKindISRC:         7 * 24 * time.Hour,
	}, 48*time.Hour); err != nil {
		log.Printf("WARN prune mb_entity_cache: %v", err)
	}
}

// DailyBackupConfig controls automated compressed DB/config snapshots.
type DailyBackupConfig struct {
	Enabled     bool `json:"enabled"`
	RetainCount int  `json:"retain_count"`
}

// RunDailyMaintenanceAndBackup runs once every 24h to ANALYZE library tables
// and optionally write a compressed .json.gz snapshot in <staging>/.backups.
func (w *Worker) RunDailyMaintenanceAndBackup(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !w.st.HasDB() {
		return nil
	}
	acquired, err := store.RunWithRefreshLease(ctx, w.st, "daily-maintenance-backup", store.NewLeaseOwnerID("worker"), 10*time.Minute, 2*time.Minute, func(leaseCtx context.Context) error {
		return w.runDailyMaintenanceAndBackupLocked(leaseCtx, now)
	})
	if err != nil {
		return err
	}
	if !acquired {
		domain.Debugf("worker: daily maintenance/backup skipped (lease held)")
	}
	return nil
}

func (w *Worker) runDailyMaintenanceAndBackupLocked(ctx context.Context, now time.Time) error {
	var lastMaint time.Time
	if raw, _, ok, err := w.st.State().Get(ctx, "last_daily_maint_at"); err == nil && ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &lastMaint)
	}
	if lastMaint.IsZero() || now.Sub(lastMaint) >= 24*time.Hour {
		if err := w.st.Tracks().AnalyzeLibraryTables(ctx); err != nil {
			domain.Debugf("worker: daily ANALYZE err=%v", err)
		}
		w.pruneDBTables(ctx, now)
		if enc, err := json.Marshal(now); err == nil {
			_ = w.st.State().Set(ctx, "last_daily_maint_at", string(enc))
		}
	}
	w.runOvernightReplayGainPass(ctx, now)

	cfg := DailyBackupConfig{Enabled: true, RetainCount: 7}
	if raw, _, ok, err := w.st.State().Get(ctx, "daily_backup_config"); err == nil && ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	if !cfg.Enabled {
		return nil
	}
	var lastBackup time.Time
	if raw, _, ok, err := w.st.State().Get(ctx, "last_daily_backup_at"); err == nil && ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &lastBackup)
	}
	if !lastBackup.IsZero() && now.Sub(lastBackup) < 24*time.Hour {
		return nil
	}
	_, stagingRoot, _ := w.dirs()
	if !isExistingDir(stagingRoot) {
		return nil
	}
	snap := w.buildDailyBackupSnapshot(ctx, now)
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("marshal daily backup: %w", err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(rawJSON); err != nil {
		_ = gz.Close()
		return fmt.Errorf("compress daily backup: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("close daily backup gzip: %w", err)
	}
	backupDir := filepath.Join(filepath.Clean(stagingRoot), ".backups")
	name := fmt.Sprintf("music-daemon-%s-%09d.json.gz", now.Format("20060102-150405"), now.Nanosecond())
	dst := filepath.Join(backupDir, name)
	if w.guard != nil {
		if _, gErr := w.guard.AssertWritablePath(dst); gErr != nil {
			return gErr
		}
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return fmt.Errorf("create daily backup dir: %w", err)
	}
	if err := tagger.AtomicWriteFile(ctx, dst, gzBuf.Bytes(), 0o644, w.guard); err != nil {
		return err
	}
	retain := max(cfg.RetainCount, 1)
	pruneBackupDir(backupDir, retain, w.guard)
	if enc, err := json.Marshal(now); err == nil {
		_ = w.st.State().Set(ctx, "last_daily_backup_at", string(enc))
	}
	domain.Debugf("worker: wrote daily compressed backup %s (retain=%d)", dst, retain)
	return nil
}

func isExistingDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir()
}

func (w *Worker) buildDailyBackupSnapshot(ctx context.Context, now time.Time) map[string]any {
	return BuildBackupSnapshotMap(ctx, w.st, now)
}

// BuildBackupSnapshotMap constructs a JSON-serializable backup snapshot from the
// database state, including all artists, wanted items, monitoring presets, import lists,
// and persisted settings (directories, sleep, hygiene, release prefs, upgrade, lyrics).
func BuildBackupSnapshotMap(ctx context.Context, st *store.Store, now time.Time) map[string]any {
	artists, _ := st.Artists().ListArtists(ctx, "")
	assignments, _ := st.Artists().ListArtistRuleAssignments(ctx)
	presets, _ := st.Artists().ListMonitoringPresets(ctx)
	type backupArtist struct {
		store.ArtistRow
		RuleMode       string          `json:"rule_mode,omitempty"`
		RulePresetID   int64           `json:"rule_preset_id,omitempty"`
		RulePresetName string          `json:"rule_preset_name,omitempty"`
		Rule           json.RawMessage `json:"rule,omitempty"`
	}
	artistPayloads := make([]backupArtist, 0, len(artists))
	for _, a := range artists {
		ba := backupArtist{ArtistRow: a}
		norm := domain.NormalizeMBID(a.MBID)
		if asgn, ok := assignments[norm]; ok {
			ba.RuleMode = string(asgn.Mode)
			ba.RulePresetID = asgn.PresetID
			ba.RulePresetName = asgn.PresetName
			if asgn.Mode == domain.RuleModeCustom && strings.TrimSpace(string(asgn.Rule.Scope)) != "" {
				if raw, err := json.Marshal(asgn.Rule); err == nil {
					ba.Rule = json.RawMessage(raw)
				}
			}
		} else if rawRule, _, ok, err := st.State().Get(ctx, "artist_rule:"+norm); err == nil && ok && strings.TrimSpace(rawRule) != "" {
			ba.Rule = json.RawMessage(rawRule)
		}
		artistPayloads = append(artistPayloads, ba)
	}
	wanted, _ := st.Wanted().ListAllWanted(ctx)
	snap := map[string]any{
		"version":      1,
		"exported_at":  now.Format(time.RFC3339),
		"artists":      artistPayloads,
		"wanted_items": wanted,
	}
	if len(presets) > 0 {
		snap["monitoring_presets"] = presets
	}
	if lists, err := st.State().ListImportLists(ctx); err == nil && len(lists) > 0 {
		snap["import_lists"] = lists
	}
	if rawPaused, _, ok, err := st.State().Get(ctx, store.StateKeyQueuePaused); err == nil && ok && strings.TrimSpace(rawPaused) != "" {
		snap["queue_paused"] = strings.EqualFold(strings.TrimSpace(rawPaused), "true")
	}
	for _, spec := range []struct {
		stateKey  string
		jsonField string
	}{
		{store.StateKeyDefaultRule, "default_monitoring_rule"},
		{store.StateKeyPathRules, "path_rules"},
		{store.StateKeyDirectoryConfig, "directories"},
		{store.StateKeySleepConfig, "sleep_config"},
		{store.StateKeyHygieneConfig, "hygiene_config"},
		{store.StateKeyReleasePrefs, "release_prefs"},
		{store.StateKeyUpgradePolicy, "upgrade_policy"},
		{store.StateKeyLyricsConfig, "lyrics_config"},
		{store.StateKeyCoverArtConfig, "coverart_config"},
		{"daily_backup_config", "daily_backup_config"},
	} {
		if raw, _, ok, err := st.State().Get(ctx, spec.stateKey); err == nil && ok && strings.TrimSpace(raw) != "" {
			snap[spec.jsonField] = json.RawMessage(raw)
		}
	}
	return snap
}

func pruneBackupDir(dir string, retain int, guard *tagger.PathGuard) {
	if guard != nil {
		if _, err := guard.AssertWritablePath(dir); err != nil {
			return
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  time.Time
	}
	var items []item
	var totalBytes int64
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		full := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".tmp") || strings.Contains(name, ".tmp.") {
			_ = os.Remove(full)
			continue
		}
		if !strings.HasSuffix(name, ".json.gz") {
			continue
		}
		if info, iErr := ent.Info(); iErr == nil {
			items = append(items, item{path: full, size: info.Size(), mod: info.ModTime()})
			totalBytes += info.Size()
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].mod.After(items[j].mod)
	})
	const maxBackupBytes int64 = 256 << 20
	for i, it := range items {
		if i >= retain || totalBytes > maxBackupBytes {
			if os.Remove(it.path) == nil {
				totalBytes -= it.size
			}
		}
	}
}

func sweepCacheDirByAgeAndBytes(now time.Time, dir string, maxAge time.Duration, maxBytes int64, guard *tagger.PathGuard) int {
	if guard != nil {
		if ro, err := guard.IsReadOnlyPath(dir); err != nil || ro {
			return 0
		}
		if _, err := guard.AssertWritablePath(dir); err != nil {
			return 0
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type cacheFile struct {
		path string
		size int64
		mod  time.Time
	}
	cutoff := now.Add(-maxAge)
	removed := 0
	var kept []cacheFile
	var total int64
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		if maxAge > 0 && info.ModTime().Before(cutoff) {
			if os.Remove(full) == nil {
				removed++
			}
			continue
		}
		kept = append(kept, cacheFile{path: full, size: info.Size(), mod: info.ModTime()})
		total += info.Size()
	}
	if maxBytes > 0 && total > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].mod.Before(kept[j].mod)
		})
		for _, f := range kept {
			if total <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				total -= f.size
				removed++
			}
		}
	}
	return removed
}

func (w *Worker) loadRevertedBackupSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	if !w.st.HasDB() {
		return out
	}
	paths, err := w.st.Audit().ListRevertedBackupPaths(ctx, 2000)
	if err != nil {
		return out
	}
	for _, p := range paths {
		out[filepath.Clean(p)] = true
	}
	return out
}

func (w *Worker) sweepAuditTrashDir(now time.Time, trashDir string, reverted map[string]bool) int {
	if strings.TrimSpace(trashDir) == "" {
		return 0
	}
	entries, err := os.ReadDir(trashDir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-auditTrashRetention)
	removed := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		full := filepath.Join(trashDir, ent.Name())
		if w.guard != nil {
			resolved, gErr := w.guard.AssertWritablePath(full)
			if gErr != nil {
				continue
			}
			full = resolved
		}
		isReverted := reverted[filepath.Clean(full)]
		if !isReverted {
			info, iErr := ent.Info()
			if iErr != nil || !info.ModTime().Before(cutoff) {
				continue
			}
		}
		if os.Remove(full) == nil {
			removed++
		}
	}
	return removed
}

func (w *Worker) sweepUploadTempsDir(now time.Time, uploadsDir string) int {
	entries, err := os.ReadDir(uploadsDir)
	if err != nil {
		return 0
	}
	cutoff := now.Add(-uploadTempRetention)
	removed := 0
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		dir := filepath.Join(uploadsDir, ent.Name())
		if w.guard != nil {
			resolved, gErr := w.guard.AssertWritablePath(dir)
			if gErr != nil {
				continue
			}
			dir = resolved
		}
		ts := uploadSessionDirTimestamp(dir, ent)
		if ts.IsZero() || !ts.Before(cutoff) {
			continue
		}
		if os.RemoveAll(dir) == nil {
			removed++
		}
	}
	return removed
}

func uploadSessionDirTimestamp(dir string, ent os.DirEntry) time.Time {
	if raw, err := os.ReadFile(filepath.Join(dir, "session.json")); err == nil {
		var meta struct {
			UpdatedAt time.Time `json:"updated_at"`
			CreatedAt time.Time `json:"created_at"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			if !meta.UpdatedAt.IsZero() {
				return meta.UpdatedAt
			}
			if !meta.CreatedAt.IsZero() {
				return meta.CreatedAt
			}
		}
	}
	if info, err := ent.Info(); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}

func (w *Worker) runOvernightReplayGainPass(ctx context.Context, now time.Time) {
	if w.st == nil || !w.st.HasDB() || w.tagger == nil {
		return
	}
	hyg := w.loadHygieneConfig(ctx)
	if !hyg.EnableReplayGain {
		return
	}
	var lastRG time.Time
	if raw, _, ok, err := w.st.State().Get(ctx, "last_replaygain_pass_at"); err == nil && ok && raw != "" {
		_ = json.Unmarshal([]byte(raw), &lastRG)
	}
	if !lastRG.IsZero() && now.Sub(lastRG) < 24*time.Hour {
		return
	}
	if _, err := RunReplayGainPass(ctx, w.st, w.tagger.Backend(), w.guard); err != nil {
		domain.Debugf("worker: overnight replaygain pass err=%v", err)
		return
	}
	if enc, err := json.Marshal(now); err == nil {
		_ = w.st.State().Set(ctx, "last_replaygain_pass_at", string(enc))
	}
}

// RunReplayGainPass computes and writes album/track ReplayGain tags for writable
// album directories that do not yet have cached loudness metadata.
func RunReplayGainPass(ctx context.Context, st *store.Store, tb tagger.TagBackend, guard *tagger.PathGuard) (int, error) {
	if st == nil || !st.HasDB() || tb == nil {
		return 0, nil
	}
	missingRows, err := st.Tracks().ListWritableTracksMissingLoudness(ctx)
	if err != nil {
		return 0, err
	}
	if len(missingRows) == 0 {
		return 0, nil
	}
	ffmpegBin := "ffmpeg"
	if fb, ok := tb.(*FFmpegTagBackend); ok && fb.FFmpegBin != "" {
		ffmpegBin = fb.FFmpegBin
	}
	dirPaths := make(map[string][]string)
	var dirs []string
	for _, r := range missingRows {
		if r.ReadOnly || strings.TrimSpace(r.Path) == "" {
			continue
		}
		dir := filepath.Dir(r.Path)
		if _, exists := dirPaths[dir]; !exists {
			dirs = append(dirs, dir)
		}
		dirPaths[dir] = append(dirPaths[dir], r.Path)
	}
	processed := 0
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		paths := dirPaths[dir]
		if len(paths) == 0 {
			continue
		}
		if rgErr := ApplyAlbumReplayGainWithTracks(ctx, st.Tracks(), ffmpegBin, paths, guard); rgErr != nil {
			domain.Debugf("worker: replaygain pass dir=%s err=%v", dir, rgErr)
			continue
		}
		processed++
	}
	return processed, nil
}
