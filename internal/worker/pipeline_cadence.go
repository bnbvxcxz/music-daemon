package worker

import (
	"context"
	"log"
	"strconv"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type cadenceTracker struct {
	LastScanAt          time.Time `json:"last_scan_at"`
	LastMissingAt       time.Time `json:"last_missing_at"`
	LastCleanupAt       time.Time `json:"last_cleanup_at"`
	LastBackupAt        time.Time `json:"last_backup_at"`
	LastImportSyncAt    time.Time `json:"last_import_sync_at"`
	LastUpgradeAt       time.Time `json:"last_upgrade_at"`
	lastScanAt          time.Time
	lastMissingAt       time.Time
	lastCleanupAt       time.Time
	lastCleanupErrAt    time.Time
	lastBackupAt        time.Time
	lastBackupErrAt     time.Time
	lastImportSyncAt    time.Time
	lastUpgradeAt       time.Time
	lastArtistSyncAt    time.Time
	LastArtistSyncAt    time.Time `json:"last_artist_sync_at"`
	lastMetadataMatchAt time.Time
	LastMetadataMatchAt time.Time `json:"last_metadata_match_at"`
}

const cadenceStateKey = "cadence_tracker"

func (w *Worker) loadCadenceTracker(ctx context.Context, now time.Time) cadenceTracker {
	st := cadenceTracker{
		lastScanAt:          now,
		lastMissingAt:       now,
		lastCleanupAt:       now,
		lastImportSyncAt:    now,
		lastArtistSyncAt:    now,
		lastMetadataMatchAt: now,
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
	setIfNonZero(&dst.lastBackupAt, saved.LastBackupAt)
	setIfNonZero(&dst.lastImportSyncAt, saved.LastImportSyncAt)
	setIfNonZero(&dst.lastUpgradeAt, saved.LastUpgradeAt)
	setIfNonZero(&dst.lastArtistSyncAt, saved.LastArtistSyncAt)
	setIfNonZero(&dst.lastMetadataMatchAt, saved.LastMetadataMatchAt)
}

func (w *Worker) saveCadenceTracker(ctx context.Context, st *cadenceTracker) {
	if w.st == nil || !w.st.HasDB() || st == nil {
		return
	}
	st.LastScanAt = st.lastScanAt
	st.LastMissingAt = st.lastMissingAt
	st.LastCleanupAt = st.lastCleanupAt
	st.LastBackupAt = st.lastBackupAt
	st.LastImportSyncAt = st.lastImportSyncAt
	st.LastUpgradeAt = st.lastUpgradeAt
	st.LastArtistSyncAt = st.lastArtistSyncAt
	st.LastMetadataMatchAt = st.lastMetadataMatchAt
	if err := w.st.State().SetJSON(ctx, cadenceStateKey, st); err != nil {
		log.Printf("WARN cadence: save tracker: %v", err)
	}
}

func (w *Worker) runPeriodicCadence(ctx context.Context, now time.Time, st *cadenceTracker) {
	w.mu.RLock()
	sched := w.scheduler
	w.mu.RUnlock()
	if sched == nil || w.queue == nil {
		return
	}
	prev := *st
	cfg := sched.Config()
	if cfg.ScanMinutes > 0 && now.Sub(st.lastScanAt) >= time.Duration(cfg.ScanMinutes)*time.Minute {
		if _, err := w.queue.EnqueueIdempotent(ctx, JobKindLibraryScan, map[string]any{"source": "cadence"}, "source", "cadence", now); err != nil {
			log.Printf("WARN cadence: enqueue library scan: %v", err)
		} else {
			st.lastScanAt = now
		}
	}
	if sched.ShouldRunHeavyJob(now, false) {
		w.runHeavyCadence(ctx, now, cfg, st)
	}
	if *st != prev {
		w.saveCadenceTracker(ctx, st)
	}
}

func (w *Worker) runHeavyCadence(ctx context.Context, now time.Time, cfg SleepConfig, st *cadenceTracker) {
	if cfg.MissingHours > 0 && now.Sub(st.lastMissingAt) >= time.Duration(cfg.MissingHours)*time.Hour {
		if _, err := w.queue.EnqueueIdempotent(ctx, JobKindLyricsBackfill, LyricsBackfillPayload{Limit: 100}, "source", "cadence", now); err != nil {
			log.Printf("WARN cadence: enqueue lyrics backfill: %v", err)
		} else {
			st.lastMissingAt = now
		}
	}
	if cfg.MissingHours > 0 && now.Sub(st.lastImportSyncAt) >= time.Duration(cfg.MissingHours)*time.Hour {
		if err := w.SyncAllImportLists(ctx); err != nil {
			log.Printf("WARN cadence: sync import lists: %v", err)
		} else {
			st.lastImportSyncAt = now
		}
	}
	if !st.lastArtistSyncAt.IsZero() && now.Sub(st.lastArtistSyncAt) >= time.Hour {
		if _, err := w.queue.EnqueueIdempotent(ctx, JobKindArtistSync, ArtistSyncPayload{Limit: 5}, "source", "cadence", now); err != nil {
			log.Printf("WARN cadence: enqueue artist sync: %v", err)
		} else {
			st.lastArtistSyncAt = now
		}
	}
	w.enqueueCadenceMetadataMatch(ctx, now, cfg, st)
	if w.isUpgradePolicyEnabled(ctx) {
		interval := time.Duration(max(cfg.MissingHours, 6)) * time.Hour
		if now.Sub(st.lastUpgradeAt) >= interval {
			if _, err := w.queue.EnqueueIdempotent(ctx, JobKindUpgradePass, map[string]any{"source": "cadence"}, "source", "cadence", now); err != nil {
				log.Printf("WARN cadence: enqueue upgrade pass: %v", err)
			} else {
				st.lastUpgradeAt = now
			}
		}
	}
	const cadenceErrBackoff = 15 * time.Minute
	if cfg.CleanupHours > 0 && now.Sub(st.lastCleanupAt) >= time.Duration(cfg.CleanupHours)*time.Hour && now.Sub(st.lastCleanupErrAt) >= cadenceErrBackoff {
		_, leaseErr := w.queue.SweepExpiredLeases(ctx)
		_ = w.SweepOrphanedStaging(ctx, time.Duration(cfg.CleanupHours)*time.Hour)
		_, _ = w.SweepAuditTrashAndUploads(ctx, now)
		if leaseErr != nil {
			st.lastCleanupErrAt = now
			log.Printf("WARN cadence: cleanup error (leases=%v)", leaseErr)
		} else {
			st.lastCleanupAt = now
			st.lastCleanupErrAt = time.Time{}
		}
	}
	if cfg.CleanupHours > 0 && now.Sub(st.lastBackupAt) >= time.Duration(cfg.CleanupHours)*time.Hour && now.Sub(st.lastBackupErrAt) >= cadenceErrBackoff {
		if backupErr := w.RunDailyMaintenanceAndBackup(ctx, now); backupErr != nil {
			st.lastBackupErrAt = now
			log.Printf("WARN cadence: backup error: %v", backupErr)
		} else {
			st.lastBackupAt = now
			st.lastBackupErrAt = time.Time{}
		}
	}
}

func (w *Worker) enqueueCadenceMetadataMatch(ctx context.Context, now time.Time, cfg SleepConfig, st *cadenceTracker) {
	metaInterval := time.Duration(max(cfg.MissingHours, 6)) * time.Hour
	if elapsed := now.Sub(st.lastMetadataMatchAt); elapsed < metaInterval {
		domain.Debugf("cadence: metadata_match skipped (interval=%s elapsed=%s next_due_in=%s)",
			metaInterval, elapsed.Round(time.Second), (metaInterval - elapsed).Round(time.Second))
		return
	}
	if _, err := w.queue.EnqueueIdempotent(ctx, JobKindMetadataMatch, MetadataMatchPayload{Limit: defaultMetadataMatchLimit, Source: "cadence"}, "source", "cadence", now); err != nil {
		log.Printf("WARN cadence: enqueue metadata match: %v", err)
		return
	}
	st.lastMetadataMatchAt = now
}

// AllowScheduledMonitor reports whether scheduled artist monitoring may run at now.
func (w *Worker) AllowScheduledMonitor(now time.Time) bool {
	if w == nil {
		return true
	}
	w.mu.RLock()
	sched := w.scheduler
	w.mu.RUnlock()
	if sched == nil {
		return true
	}
	return sched.ShouldRunHeavyJob(now, false)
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
