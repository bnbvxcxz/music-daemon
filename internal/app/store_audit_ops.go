package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func (b *StoreBackend) stagingRootForAudit(ctx context.Context) string {
	dirs := b.loadDirectoryConfig(ctx)
	if st := strings.TrimSpace(dirs.StagingRoot); st != "" {
		return st
	}
	if b.guard != nil {
		wRoots, _ := b.guard.Roots()
		if len(wRoots) > 0 {
			return wRoots[0]
		}
	}
	return ""
}

func (b *StoreBackend) recordAudit(ctx context.Context, action, target, detail string) {
	if b.audit == nil {
		return
	}
	if _, err := b.audit.Record(ctx, action, target, detail, "", nil); err != nil {
		log.Printf("WARN audit record failed action=%s target=%s: %v", action, target, err)
	}
}

func (b *StoreBackend) recordTagAudit(ctx context.Context, st *store.Store, action, path, detail string, prev tagger.AudioTags) {
	if b.audit == nil {
		return
	}
	hash, hErr := worker.FileSHA256(path)
	if hErr != nil {
		log.Printf("WARN tag audit sha256 failed path=%s: %v", path, hErr)
	}
	payload := worker.TagRollbackPayload{
		Path:           path,
		Prev:           prev,
		ExpectedSHA256: hash,
	}
	if st != nil && st.HasDB() {
		if _, err := b.audit.RecordWithStore(ctx, st, action, path, detail, worker.UndoKindTagRollback, payload); err != nil {
			log.Printf("WARN audit record failed action=%s target=%s: %v", action, path, err)
		}
		return
	}
	if _, err := b.audit.Record(ctx, action, path, detail, worker.UndoKindTagRollback, payload); err != nil {
		log.Printf("WARN audit record failed action=%s target=%s: %v", action, path, err)
	}
}

// WriteCoverWithAudit writes cover art bytes to disk and records an audit entry.
func (b *StoreBackend) WriteCoverWithAudit(ctx context.Context, dst string, data []byte, detail string) error {
	stagingRoot := b.stagingRootForAudit(ctx)
	backupPath, existed, bErr := worker.StageBackupBeforeOverwrite(ctx, dst, stagingRoot, b.guard)
	if bErr != nil {
		return fmt.Errorf("backup existing cover %s: %w", dst, bErr)
	}
	if err := tagger.AtomicWriteFile(ctx, dst, data, 0o644, b.guard); err != nil {
		return fmt.Errorf("write cover %s: %w", dst, err)
	}
	if b.audit != nil {
		b.recordFileOverwriteAudit(ctx, "cover_write", dst, backupPath, existed, detail)
	}
	return nil
}

func (b *StoreBackend) stageFileBackup(ctx context.Context, path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	bak, existed, err := worker.StageBackupBeforeOverwrite(ctx, path, b.stagingRootForAudit(ctx), b.guard)
	if err != nil {
		log.Printf("WARN stage backup failed path=%s: %v", path, err)
		return "", false
	}
	return bak, existed && bak != ""
}

func (b *StoreBackend) recordFileOverwriteAudit(ctx context.Context, action, dst, backupPath string, existed bool, detail string) {
	if b.audit == nil {
		return
	}
	hash, hErr := worker.FileSHA256(dst)
	if hErr != nil {
		log.Printf("WARN overwrite audit sha256 failed path=%s: %v", dst, hErr)
	}
	if _, err := b.audit.Record(ctx, action, dst, detail, worker.UndoKindFileRestore, worker.FileRestorePayload{
		TargetPath:     dst,
		BackupPath:     backupPath,
		ExistedBefore:  existed && backupPath != "",
		ExpectedSHA256: hash,
	}); err != nil {
		log.Printf("WARN audit record failed action=%s target=%s: %v", action, dst, err)
	}
}

// WriteLyricsSidecarWithAudit writes a lyrics sidecar file and records an audit entry.
func (b *StoreBackend) WriteLyricsSidecarWithAudit(ctx context.Context, lrcPath, lyricsContent string) error {
	stagingRoot := b.stagingRootForAudit(ctx)
	trimmed := strings.TrimSpace(lyricsContent)
	if trimmed == "" {
		payload, removed, err := worker.StageDelete(ctx, lrcPath, stagingRoot, b.guard)
		if err != nil {
			return fmt.Errorf("remove lrc sidecar %s: %w", lrcPath, err)
		}
		if removed && b.audit != nil {
			_, _ = b.audit.Record(ctx, "lyrics_update", lrcPath, "removed lrc sidecar", worker.UndoKindFileRestore, payload)
		}
		return nil
	}
	backupPath, existed, bErr := worker.StageBackupBeforeOverwrite(ctx, lrcPath, stagingRoot, b.guard)
	if bErr != nil {
		return fmt.Errorf("backup lrc sidecar %s: %w", lrcPath, bErr)
	}
	data := []byte(trimmed + "\n")
	if err := tagger.AtomicWriteFile(ctx, lrcPath, data, 0o644, b.guard); err != nil {
		return fmt.Errorf("write lrc sidecar %s: %w", lrcPath, err)
	}
	if b.audit != nil {
		hash, _ := worker.FileSHA256(lrcPath)
		_, _ = b.audit.Record(ctx, "lyrics_update", lrcPath, "track lyrics sidecar update", worker.UndoKindFileRestore, worker.FileRestorePayload{
			TargetPath:     lrcPath,
			BackupPath:     backupPath,
			ExistedBefore:  existed,
			ExpectedSHA256: hash,
		})
	}
	return nil
}

func (b *StoreBackend) deleteTrackFileWithAudit(ctx context.Context, trackID int64, path, action, detail string) error {
	if b.scanner != nil {
		unlockScan := b.scanner.RLockMutation()
		defer unlockScan()
	}
	stagingRoot := b.stagingRootForAudit(ctx)
	payload, deleted, err := worker.StageDelete(ctx, path, stagingRoot, b.guard)
	if err != nil {
		return err
	}
	resolved := path
	if deleted && payload.TargetPath != "" {
		resolved = payload.TargetPath
	}

	deleteInStore := func(txSt *store.Store) error {
		return b.deleteTrackDBAndAudit(ctx, txSt, trackID, resolved, action, detail, deleted, payload)
	}

	if b.st != nil && b.st.HasDB() {
		if txErr := b.st.InTx(ctx, action+" tx", deleteInStore); txErr != nil {
			if deleted && payload.BackupPath != "" && payload.TargetPath != "" {
				_ = tagger.MoveFileOverwrite(context.WithoutCancel(ctx), payload.BackupPath, payload.TargetPath, b.guard)
			}
			return txErr
		}
		return nil
	}
	return deleteInStore(nil)
}

func (b *StoreBackend) deleteTrackDBAndAudit(ctx context.Context, txSt *store.Store, trackID int64, resolved, action, detail string, deleted bool, payload worker.FileRestorePayload) error {
	if err := deleteTrackRows(ctx, txSt, trackID, resolved); err != nil {
		return err
	}
	if b.audit != nil && deleted {
		if _, err := b.audit.RecordWithStore(ctx, txSt, action, resolved, detail, worker.UndoKindFileRestore, payload); err != nil {
			return err
		}
	}
	return nil
}

func deleteTrackRows(ctx context.Context, txSt *store.Store, trackID int64, resolved string) error {
	if txSt == nil || !txSt.HasDB() {
		return nil
	}
	if trackID > 0 {
		if err := txSt.Tracks().DeleteTrackByID(ctx, trackID); err != nil {
			return err
		}
	} else {
		if err := txSt.Tracks().DeleteTrackByPath(ctx, resolved); err != nil {
			return err
		}
	}
	if err := txSt.Tracks().DeleteTrackMetaByPaths(ctx, []string{resolved}); err != nil {
		return err
	}
	return txSt.Tracks().RefreshLibrarySummaries(ctx)
}

func (b *StoreBackend) postAuditRevertRefresh(ctx context.Context, reason string) {
	if b.queue != nil {
		_, _ = b.queue.Enqueue(ctx, worker.JobKindLibraryScan, worker.LibraryScanPayload{Reason: reason}, time.Now().UTC())
	}
	b.triggerSubsonicScan(ctx)
}

// ListAudit returns keyset-paginated audit entries, distinct actors, total count, and next cursor ID.
func (b *StoreBackend) ListAudit(ctx context.Context, actionFilter, actorFilter string, limit int, cursorID int64) ([]worker.AuditEntry, []string, int, int64, error) {
	entries, total, nextCursor, err := b.audit.ListPageWithCursor(ctx, actionFilter, actorFilter, limit, cursorID)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	actors, _ := b.audit.ListActors(ctx)
	return entries, actors, total, nextCursor, nil
}

// RevertAuditByActor safely reverts all unreverted reversible actions for actor.
func (b *StoreBackend) RevertAuditByActor(ctx context.Context, actor string) (worker.ActorRevertSummary, error) {
	summary, err := b.audit.RevertByActor(ctx, actor, b.guard, b.tagBackend)
	if err != nil {
		return summary, err
	}
	if summary.Reverted > 0 {
		b.postAuditRevertRefresh(ctx, "audit_revert_actor:"+actor)
	}
	return summary, nil
}

func maybeAudioUndoScanReason(target string) bool {
	ext := strings.ToLower(filepath.Ext(target))
	return matcher.IsAudioFile(target) || ext == ".lrc" || ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp"
}

func (b *StoreBackend) refreshAfterSingleUndo(ctx context.Context, id int64) {
	entries, _ := b.audit.ListFiltered(ctx, "", "", 100)
	for _, e := range entries {
		if e.ID == id && (e.Action == "delete_track" || e.Action == "release_delete" || e.Action == "delete_duplicate" || e.Action == "upload_import" || maybeAudioUndoScanReason(e.Target)) {
			b.postAuditRevertRefresh(ctx, fmt.Sprintf("audit_undo:%d", id))
			return
		}
	}
	if _, err := os.Stat(b.stagingRootForAudit(ctx)); err == nil {
		b.triggerSubsonicScan(ctx)
	}
}
