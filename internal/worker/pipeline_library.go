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
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type cadenceTracker struct {
	LastScanAt       time.Time `json:"last_scan_at"`
	LastMissingAt    time.Time `json:"last_missing_at"`
	LastCleanupAt    time.Time `json:"last_cleanup_at"`
	LastImportSyncAt time.Time `json:"last_import_sync_at"`
	LastUpgradeAt    time.Time `json:"last_upgrade_at"`
	lastScanAt       time.Time
	lastMissingAt    time.Time
	lastCleanupAt    time.Time
	lastImportSyncAt time.Time
	lastUpgradeAt    time.Time
	lastArtistSyncAt time.Time
	LastArtistSyncAt time.Time `json:"last_artist_sync_at"`
}

const cadenceStateKey = "cadence_tracker"

func (w *Worker) loadCadenceTracker(ctx context.Context, now time.Time) cadenceTracker {
	st := cadenceTracker{
		lastScanAt:       now,
		lastMissingAt:    now,
		lastCleanupAt:    now,
		lastImportSyncAt: now,
		lastArtistSyncAt: now,
	}
	if w.st == nil || !w.st.HasDB() {
		return st
	}
	var saved cadenceTracker
	if ok, _ := w.st.State().GetJSON(ctx, cadenceStateKey, &saved); ok {
		mergeSavedCadence(&st, saved)
	}
	return st
}

func mergeSavedCadence(dst *cadenceTracker, saved cadenceTracker) {
	setIfNonZero := func(target *time.Time, val time.Time) {
		if !val.IsZero() {
			*target = val
		}
	}
	setIfNonZero(&dst.lastScanAt, saved.LastScanAt)
	setIfNonZero(&dst.lastMissingAt, saved.LastMissingAt)
	setIfNonZero(&dst.lastCleanupAt, saved.LastCleanupAt)
	setIfNonZero(&dst.lastImportSyncAt, saved.LastImportSyncAt)
	setIfNonZero(&dst.lastUpgradeAt, saved.LastUpgradeAt)
	setIfNonZero(&dst.lastArtistSyncAt, saved.LastArtistSyncAt)
}

func (w *Worker) saveCadenceTracker(ctx context.Context, st *cadenceTracker) {
	if w.st == nil || !w.st.HasDB() || st == nil {
		return
	}
	st.LastScanAt = st.lastScanAt
	st.LastMissingAt = st.lastMissingAt
	st.LastCleanupAt = st.lastCleanupAt
	st.LastImportSyncAt = st.lastImportSyncAt
	st.LastUpgradeAt = st.lastUpgradeAt
	st.LastArtistSyncAt = st.lastArtistSyncAt
	_ = w.st.State().SetJSON(ctx, cadenceStateKey, st)
}

func (w *Worker) runPeriodicCadence(ctx context.Context, now time.Time, st *cadenceTracker) {
	w.mu.RLock()
	sched := w.scheduler
	w.mu.RUnlock()
	if sched == nil || w.queue == nil {
		return
	}
	cfg := sched.Config()
	if cfg.ScanMinutes > 0 && now.Sub(st.lastScanAt) >= time.Duration(cfg.ScanMinutes)*time.Minute {
		_, _ = w.queue.EnqueueIdempotent(ctx, JobKindLibraryScan, map[string]any{"source": "cadence"}, "source", "cadence", now)
		st.lastScanAt = now
	}
	if !sched.ShouldRunHeavyJob(now, false) {
		return
	}
	if cfg.MissingHours > 0 && now.Sub(st.lastMissingAt) >= time.Duration(cfg.MissingHours)*time.Hour {
		_, _ = w.queue.Enqueue(ctx, JobKindLyricsBackfill, LyricsBackfillPayload{Limit: 100}, now)
		st.lastMissingAt = now
	}
	if cfg.MissingHours > 0 && now.Sub(st.lastImportSyncAt) >= time.Duration(cfg.MissingHours)*time.Hour {
		_ = w.SyncAllImportLists(ctx)
		st.lastImportSyncAt = now
	}
	if !st.lastArtistSyncAt.IsZero() && now.Sub(st.lastArtistSyncAt) >= time.Hour {
		_, _ = w.queue.EnqueueIdempotent(ctx, JobKindArtistSync, ArtistSyncPayload{Limit: 5}, "source", "cadence", now)
		st.lastArtistSyncAt = now
	}
	if w.isUpgradePolicyEnabled(ctx) {
		interval := time.Duration(max(cfg.MissingHours, 6)) * time.Hour
		if now.Sub(st.lastUpgradeAt) >= interval {
			_, _ = w.queue.Enqueue(ctx, JobKindUpgradePass, map[string]any{"source": "cadence"}, now)
			st.lastUpgradeAt = now
		}
	}
	if cfg.CleanupHours > 0 && now.Sub(st.lastCleanupAt) >= time.Duration(cfg.CleanupHours)*time.Hour {
		_, _ = w.queue.SweepExpiredLeases(ctx)
		_ = w.SweepOrphanedStaging(ctx, time.Duration(cfg.CleanupHours)*time.Hour)
		_, _ = w.SweepAuditTrashAndUploads(ctx, now)
		_ = w.RunDailyMaintenanceAndBackup(ctx, now)
		st.lastCleanupAt = now
	}
	w.saveCadenceTracker(ctx, st)
}

// ArtistCheckCadence returns a shorter refresh interval for recently active artists
// and a longer interval for legacy/inactive artists.
func ArtistCheckCadence(lastReleaseDate string, now time.Time) time.Duration {
	if len(lastReleaseDate) >= 4 {
		if y, err := strconv.Atoi(lastReleaseDate[:4]); err == nil && y >= now.Year()-2 {
			return 24 * time.Hour
		}
	}
	return 7 * 24 * time.Hour
}

// IsDefaultMonitoredReleaseGroup matches studio Albums and EPs with no secondary types.
func IsDefaultMonitoredReleaseGroup(rg domain.ReleaseGroup) bool {
	pt := strings.TrimSpace(rg.PrimaryType)
	return (strings.EqualFold(pt, "Album") || strings.EqualFold(pt, "EP")) && len(rg.SecondaryTypes) == 0
}

func (w *Worker) lookupDirectArtistRule(ctx context.Context, normArtist string) (*domain.MonitoringRule, bool) {
	if !domain.IsValidMBID(normArtist) {
		return nil, false
	}
	if a, ok, err := w.st.Artists().GetArtistRuleAssignment(ctx, normArtist); err == nil && ok {
		switch strings.ToLower(strings.TrimSpace(a.Mode)) {
		case domain.RuleModeDefault:
			return nil, true
		case domain.RuleModePreset, domain.RuleModeCustom:
			if strings.TrimSpace(a.Rule.Scope) != "" {
				r := a.Rule
				return &r, false
			}
		}
		return nil, false
	}
	if r, ok, err := w.st.Artists().GetArtistRule(ctx, normArtist); err == nil && ok {
		return &r, false
	}
	var legacy domain.MonitoringRule
	if raw, _, ok, err := w.st.State().Get(ctx, "artist_rule:"+normArtist); err == nil && ok && raw != "" && json.Unmarshal([]byte(raw), &legacy) == nil {
		return &legacy, false
	}
	return nil, false
}

func (w *Worker) lookupMonitoringRule(ctx context.Context, artistMBID string) (domain.MonitoringRule, bool) {
	if !w.st.HasDB() {
		return domain.MonitoringRule{}, false
	}
	normArtist := domain.NormalizeMBID(artistMBID)
	directRule, explicitDefault := w.lookupDirectArtistRule(ctx, normArtist)
	var rules map[string]domain.MonitoringRule
	if directRule == nil && !explicitDefault {
		if raw, _, ok, err := w.st.State().Get(ctx, store.StateKeyArtistRules); err == nil && ok && raw != "" {
			_ = json.Unmarshal([]byte(raw), &rules)
		}
	}
	var defRule *domain.MonitoringRule
	if raw, _, ok, err := w.st.State().Get(ctx, "default_monitoring_rule"); err == nil && ok && raw != "" {
		var dr domain.MonitoringRule
		if json.Unmarshal([]byte(raw), &dr) == nil {
			defRule = &dr
		}
	}
	if directRule == nil && len(rules) == 0 && defRule == nil && !explicitDefault {
		return domain.MonitoringRule{}, false
	}
	return domain.ResolveArtistRule(normArtist, directRule, rules, defRule), true
}

func (w *Worker) shouldMonitorRG(ctx context.Context, artistMBID string, rg domain.ReleaseGroup) bool {
	r, found := w.lookupMonitoringRule(ctx, artistMBID)
	if !found {
		return IsDefaultMonitoredReleaseGroup(rg)
	}
	return domain.ShouldMonitorReleaseGroup(r, rg, time.Now().UTC())
}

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

func (w *Worker) handleArtistMonitor(ctx context.Context, p ArtistMonitorPayload) error {
	if ok, reason := w.rootsWritable(); !ok {
		return fmt.Errorf("worker paused: %s", reason)
	}
	if w.mb == nil {
		return fmt.Errorf("musicbrainz client is nil")
	}
	rgs, err := w.mb.ListArtistReleaseGroups(ctx, p.ArtistMBID)
	if err != nil {
		return err
	}

	domain.Debugf("artist_monitor: mbid=%s artist=%q release_groups=%d", p.ArtistMBID, p.ArtistName, len(rgs))
	ownedRGs, ownedTitles := w.loadOwnedRGAndTitles(ctx, p.ArtistName)

	for _, rg := range rgs {
		if rg.ArtistMBID == "" {
			rg.ArtistMBID = domain.NormalizeMBID(p.ArtistMBID)
		}
		if !w.shouldMonitorRG(ctx, p.ArtistMBID, rg) {
			continue
		}
		if w.st.HasDB() {
			inserted, err := w.upsertMonitoredReleaseGroup(ctx, rg)
			if err != nil {
				return err
			}
			if !inserted {
				continue
			}
			if ownedRGs[domain.NormalizeMBID(rg.MBID)] || ownedTitles[strings.ToLower(strings.TrimSpace(rg.Title))] {
				continue
			}
			wantedID, err := w.st.Wanted().InsertWanted(ctx, store.WantedInsert{
				Kind:             "release",
				ReleaseGroupMBID: rg.MBID,
				ArtistName:       p.ArtistName,
				Title:            rg.Title,
				Status:           "pending",
				RequestedBy:      "artist_monitor",
			})
			if err != nil {
				return fmt.Errorf("insert wanted_item for rg %s: %w", rg.MBID, err)
			}
			_, err = w.queue.EnqueueIdempotent(ctx, JobKindReleaseAcquire, ReleaseAcquirePayload{
				WantedID:         wantedID,
				ReleaseGroupMBID: rg.MBID,
				ArtistName:       p.ArtistName,
				Title:            rg.Title,
				Origin:           "artist_monitor",
				AutoQueued:       true,
			}, "release_group_mbid", rg.MBID, time.Now().UTC())
			if err != nil {
				return err
			}
			domain.Debugf("artist_monitor: queued wanted=%d rg=%s title=%q", wantedID, rg.MBID, rg.Title)
		}
	}

	if w.st.HasDB() {
		_ = w.st.Artists().TouchArtistChecked(ctx, domain.NormalizeMBID(p.ArtistMBID), time.Now().UTC())
	}
	return nil
}

const (
	// ArtistSyncTTL defines the ~6-month cache window for background artist metadata enrichment.
	ArtistSyncTTL     = 180 * 24 * time.Hour
	artistSyncSpacing = 2 * time.Second
)

// ArtistSyncPayload configures a gentle background artist metadata caching batch.
type ArtistSyncPayload struct {
	Limit int `json:"limit"`
}

func (w *Worker) handleArtistSync(ctx context.Context, p ArtistSyncPayload) error {
	if w.mb == nil || w.st == nil || !w.st.HasDB() {
		return nil
	}
	limit := p.Limit
	if limit <= 0 || limit > 10 {
		limit = 5
	}
	mbids, err := w.st.Artists().ListLibraryArtistMBIDsNeedingSync(ctx, ArtistSyncTTL, limit)
	if err != nil {
		return err
	}
	for i, mbid := range mbids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if i > 0 {
			t := time.NewTimer(artistSyncSpacing)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		rgs, err := w.mb.ListArtistReleaseGroups(ctx, mbid)
		if err != nil {
			if _, isBreaker := musicBrainzBreakerDeferUntil(err, time.Now().UTC()); isBreaker {
				return err
			}
			domain.Debugf("artist_sync: mbid=%s err=%v", mbid, err)
			continue
		}
		_ = store.PutEntityCacheJSON(ctx, w.st, "artist", mbid, map[string]any{
			"mbid":           mbid,
			"release_groups": rgs,
		})
		domain.Debugf("artist_sync: cached mbid=%s release_groups=%d", mbid, len(rgs))
	}
	return nil
}

// NeedsCanonicalTracklist reports whether rel is a pseudo-release or has
// missing/unindexed track metadata that should be hydrated from an official pressing.
func NeedsCanonicalTracklist(rel domain.Release) bool {
	if !domain.IsValidMBID(rel.ReleaseGroupMBID) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(rel.Status), "Pseudo-Release") || len(rel.Tracks) == 0 {
		return true
	}
	for _, tr := range rel.Tracks {
		if tr.RecordingMBID == "" || tr.DurationMS == 0 {
			return true
		}
	}
	return false
}

// MergeCanonicalTracklist enriches a pseudo-release or sparse release with
// canonical track MBIDs, durations, and title aliases from an official pressing
// while preserving the selected release's metadata and disc/track numbering.
func mergeTrackAliases(dst *domain.TrackManifest, ot domain.TrackManifest) {
	for _, alias := range append([]string{ot.Title}, ot.Aliases...) {
		alias = strings.TrimSpace(alias)
		if alias == "" || strings.EqualFold(alias, dst.Title) || domain.ContainsFold(dst.Aliases, alias) {
			continue
		}
		dst.Aliases = append(dst.Aliases, alias)
	}
}

// MergeCanonicalTracklist performs MergeCanonicalTracklist.
func MergeCanonicalTracklist(rel, official domain.Release) domain.Release {
	if len(official.Tracks) == 0 || (official.MBID != "" && official.MBID == rel.MBID) {
		return rel
	}
	if len(rel.Tracks) == 0 {
		rel.Tracks = append([]domain.TrackManifest(nil), official.Tracks...)
		return rel
	}
	bySlot := make(map[string]domain.TrackManifest, len(official.Tracks))
	for _, ot := range official.Tracks {
		d := ot.DiscNumber
		if d <= 0 {
			d = 1
		}
		bySlot[fmt.Sprintf("%d:%d", d, ot.Position)] = ot
	}
	for i := range rel.Tracks {
		d := rel.Tracks[i].DiscNumber
		if d <= 0 {
			d = 1
		}
		ot, ok := bySlot[fmt.Sprintf("%d:%d", d, rel.Tracks[i].Position)]
		if !ok && len(official.Tracks) == len(rel.Tracks) {
			ot = official.Tracks[i]
			ok = true
		}
		if !ok {
			continue
		}
		if rel.Tracks[i].RecordingMBID == "" {
			rel.Tracks[i].RecordingMBID = ot.RecordingMBID
		}
		if rel.Tracks[i].DurationMS == 0 {
			rel.Tracks[i].DurationMS = ot.DurationMS
		}
		if rel.Tracks[i].ArtistCredit == "" {
			rel.Tracks[i].ArtistCredit = ot.ArtistCredit
		}
		mergeTrackAliases(&rel.Tracks[i], ot)
	}
	return rel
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
	w.cleanupOrphanedTempRoots(ctx, 10*time.Minute)
	w.scanner.LockScan()
	defer w.scanner.UnlockScan()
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
		pruned, reconciled, pErr = w.persistWorkerScanResult(ctx, res)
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

func (w *Worker) persistWorkerScanResult(ctx context.Context, res scanner.ScanResult) (int64, int64, error) {
	if err := scanner.PersistTracks(ctx, w.st, res.Tracks); err != nil {
		return 0, 0, err
	}
	rc := w.scanner.Roots()
	allRoots := append(append([]string(nil), rc.WritableRoots...), rc.ReadOnlyRoots...)
	healthyRoots := scanner.FilterHealthyRoots(allRoots, res.Errors)
	var pruned int64
	if len(healthyRoots) > 0 {
		var pErr error
		pruned, pErr = scanner.PruneMissingTracksForRoots(ctx, w.st, healthyRoots, res.Tracks)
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
	if pruned > 0 {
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
			var se *httpclient.HTTPStatusError
			if (errors.As(err, &se) && (se.IsForbidden() || se.IsRateLimited())) || strings.Contains(err.Error(), "cooldown") {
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
	if _, tagErr := w.tagger.ApplyTags(ctx, tr.Path, tagger.TagPatch{Lyrics: &lyrText}, tagger.ApplyOptions{}); tagErr != nil {
		return false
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

func (w *Worker) upsertMonitoredReleaseGroup(ctx context.Context, rg domain.ReleaseGroup) (bool, error) {
	return w.st.Artists().UpsertNewMonitoredReleaseGroup(ctx, rg)
}

func (w *Worker) persistResolvedRelease(ctx context.Context, rel domain.Release) error {
	return w.st.Artists().UpsertRelease(ctx, rel, rel.ReleaseGroupMBID)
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
	if ok, _ := w.rootsWritable(); !ok {
		return 0, 0
	}
	_, stagingRoot, quarantineDir := w.dirs()
	reverted := w.loadRevertedBackupSet(ctx)
	trashRemoved := w.sweepAuditTrashDir(now, AuditTrashDir(stagingRoot, w.guard), reverted)
	uploadsRemoved := 0
	if trimmed := strings.TrimSpace(stagingRoot); trimmed != "" {
		cleanStage := filepath.Clean(trimmed)
		uploadsRemoved = w.sweepUploadTempsDir(now, filepath.Join(cleanStage, ".uploads"))
		sweepCacheDirByAgeAndBytes(now, filepath.Join(cleanStage, ".cover-cache"), 14*24*time.Hour, 256<<20)
		sweepCacheDirByAgeAndBytes(now, filepath.Join(cleanStage, ".spectrogram-cache"), 14*24*time.Hour, 128<<20)
	}
	if qd := strings.TrimSpace(quarantineDir); qd != "" {
		sweepCacheDirByAgeAndBytes(now, filepath.Clean(qd), 30*24*time.Hour, 2<<30)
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
	_, _ = w.st.Audit().PruneOld(ctx, 90*24*time.Hour, 500)
	_, _ = w.st.Jobs().PruneCompleted(ctx, 14*24*time.Hour)
	_, _ = w.st.Wanted().PruneCompletedHistory(ctx, 90*24*time.Hour, 500)
	_, _ = w.st.Wanted().PruneExpiredRejectedSources(ctx, now)
	_, _ = w.st.Wanted().PruneExpiredPeerCooldowns(ctx, now)
	_, _ = w.st.EntityCache().Prune(ctx, map[string]time.Duration{
		"artist":        7 * 24 * time.Hour,
		"release_group": 7 * 24 * time.Hour,
		"release":       30 * 24 * time.Hour,
	}, 48*time.Hour)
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
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return fmt.Errorf("create daily backup dir: %w", err)
	}
	name := fmt.Sprintf("music-daemon-%s.json.gz", now.Format("20060102-150405"))
	dst := filepath.Join(backupDir, name)
	if w.guard != nil {
		if _, gErr := w.guard.AssertWritablePath(dst); gErr != nil {
			return gErr
		}
	}
	if err := tagger.AtomicWriteFile(ctx, dst, gzBuf.Bytes(), 0o644, w.guard); err != nil {
		return err
	}
	retain := max(cfg.RetainCount, 1)
	pruneBackupDir(backupDir, retain)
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
	artists, _ := w.st.Artists().ListArtists(ctx, "")
	assignments, _ := w.st.Artists().ListArtistRuleAssignments(ctx)
	presets, _ := w.st.Artists().ListMonitoringPresets(ctx)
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
			ba.RuleMode = asgn.Mode
			ba.RulePresetID = asgn.PresetID
			ba.RulePresetName = asgn.PresetName
			if asgn.Mode == domain.RuleModeCustom && strings.TrimSpace(asgn.Rule.Scope) != "" {
				if raw, err := json.Marshal(asgn.Rule); err == nil {
					ba.Rule = json.RawMessage(raw)
				}
			}
		} else if rawRule, _, ok, err := w.st.State().Get(ctx, "artist_rule:"+norm); err == nil && ok && strings.TrimSpace(rawRule) != "" {
			ba.Rule = json.RawMessage(rawRule)
		}
		artistPayloads = append(artistPayloads, ba)
	}
	wanted, _ := w.st.Wanted().ListWanted(ctx, "")
	snap := map[string]any{
		"version":      1,
		"exported_at":  now.Format(time.RFC3339),
		"artists":      artistPayloads,
		"wanted_items": wanted,
	}
	if len(presets) > 0 {
		snap["monitoring_presets"] = presets
	}
	if rawDef, _, ok, err := w.st.State().Get(ctx, "default_monitoring_rule"); err == nil && ok && strings.TrimSpace(rawDef) != "" {
		snap["default_monitoring_rule"] = json.RawMessage(rawDef)
	}
	if rawRules, _, ok, err := w.st.State().Get(ctx, "path_rules"); err == nil && ok && strings.TrimSpace(rawRules) != "" {
		snap["path_rules"] = json.RawMessage(rawRules)
	}
	if rawPaused, _, ok, err := w.st.State().Get(ctx, "queue_paused"); err == nil && ok && strings.TrimSpace(rawPaused) != "" {
		snap["queue_paused"] = strings.EqualFold(strings.TrimSpace(rawPaused), "true")
	}
	return snap
}

func pruneBackupDir(dir string, retain int) {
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

func sweepCacheDirByAgeAndBytes(now time.Time, dir string, maxAge time.Duration, maxBytes int64) int {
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
	seenDir := make(map[string]bool)
	var dirs []string
	for _, r := range missingRows {
		if r.ReadOnly || strings.TrimSpace(r.Path) == "" {
			continue
		}
		dir := filepath.Dir(r.Path)
		if !seenDir[dir] {
			seenDir[dir] = true
			dirs = append(dirs, dir)
		}
	}
	processed := 0
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		prefix := dir
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		dirRows, err := st.Tracks().ListTracksByFolderPrefix(ctx, prefix)
		if err != nil {
			continue
		}
		var paths []string
		for _, dr := range dirRows {
			if !dr.ReadOnly && filepath.Dir(dr.Path) == dir {
				paths = append(paths, dr.Path)
			}
		}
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

func (w *Worker) loadOwnedRGAndTitles(ctx context.Context, artistName string) (map[string]bool, map[string]bool) {
	ownedRGs := make(map[string]bool)
	ownedTitles := make(map[string]bool)
	if !w.st.HasDB() {
		return ownedRGs, ownedTitles
	}
	if rgs, err := w.st.Tracks().ListDistinctOwnedReleaseGroupMBIDs(ctx); err == nil {
		ownedRGs = rgs
	}
	if titles, err := w.st.Tracks().ListOwnedAlbumTitlesByArtist(ctx, artistName); err == nil {
		ownedTitles = titles
	}
	return ownedRGs, ownedTitles
}
