package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const (
	// UndoKindTagRollback identifies reversible tag edits.
	UndoKindTagRollback = "tag_rollback"
	// UndoKindMoveBack identifies reversible file moves.
	UndoKindMoveBack = "move_back"
	// UndoKindFileRestore identifies reversible file overwrites, creations, and trash-staged deletes.
	UndoKindFileRestore = "file_restore"

	auditTrashDirName = ".md_audit_trash"
)

var auditBackupSeq atomic.Uint64

// FileSHA256 returns the lowercase hex SHA-256 digest of path.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s for hash: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// AuditTrashDir resolves the hidden dot-directory used for crash-safe backup and delete snapshots.
func AuditTrashDir(stagingRoot string, guard *tagger.PathGuard) string {
	if trimmed := strings.TrimSpace(stagingRoot); trimmed != "" {
		return filepath.Join(filepath.Clean(trimmed), auditTrashDirName)
	}
	if guard != nil {
		wRoots, _ := guard.Roots()
		for _, r := range wRoots {
			if rt := strings.TrimSpace(r); rt != "" {
				return filepath.Join(filepath.Clean(rt), auditTrashDirName)
			}
		}
	}
	return filepath.Join(os.TempDir(), "music-daemon-"+auditTrashDirName)
}

func nextAuditSnapshotPath(trashDir, targetPath, suffix string) string {
	seq := auditBackupSeq.Add(1)
	base := filepath.Base(strings.TrimSpace(targetPath))
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "artifact"
	}
	name := fmt.Sprintf("%d_%d_%s%s", time.Now().UTC().UnixNano(), seq, base, suffix)
	return filepath.Join(trashDir, name)
}

// StageBackupBeforeOverwrite copies an existing target file crash-safely into the audit trash
// directory before overwriting it. Returns exitedBefore=false if target does not exist.
func StageBackupBeforeOverwrite(ctx context.Context, targetPath, stagingRoot string, guard *tagger.PathGuard) (string, bool, error) {
	resolved := filepath.Clean(strings.TrimSpace(targetPath))
	if resolved == "" {
		return "", false, fmt.Errorf("target path is empty")
	}
	if guard != nil {
		var err error
		resolved, err = guard.AssertWritablePath(resolved)
		if err != nil {
			return "", false, err
		}
	}
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat backup source %s: %w", resolved, err)
	}
	trashDir := AuditTrashDir(stagingRoot, guard)
	backupPath := nextAuditSnapshotPath(trashDir, resolved, ".bak")
	if err := copyFileAtomic(ctx, resolved, backupPath, 0o600, guard); err != nil {
		return "", false, fmt.Errorf("stage backup snapshot %s: %w", backupPath, err)
	}
	return backupPath, true, nil
}

func copyFileAtomic(_ context.Context, src, dst string, mode os.FileMode, guard *tagger.PathGuard) error {
	if guard != nil {
		var err error
		dst, err = guard.AssertWritablePath(dst)
		if err != nil {
			return err
		}
	}
	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dstDir, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open backup source %s: %w", src, err)
	}
	defer in.Close()

	tmp, err := tagger.CreateTempFile(dstDir, ".md-bak-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copy backup %s: %w", src, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync backup %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close backup %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return fmt.Errorf("chmod backup %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("rename backup %s -> %s: %w", tmpPath, dst, err)
	}
	cleanup = false
	_ = tagger.SyncDir(dstDir)
	return nil
}

// StageDelete stages an existing file crash-safely into the audit trash directory before
// removing the original, returning a reversible FileRestorePayload.
func StageDelete(ctx context.Context, targetPath, stagingRoot string, guard *tagger.PathGuard) (FileRestorePayload, bool, error) {
	resolved := filepath.Clean(strings.TrimSpace(targetPath))
	if resolved == "" {
		return FileRestorePayload{}, false, fmt.Errorf("target path is empty")
	}
	if guard != nil {
		var err error
		resolved, err = guard.AssertWritablePath(resolved)
		if err != nil {
			return FileRestorePayload{}, false, err
		}
	}
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return FileRestorePayload{}, false, nil
		}
		return FileRestorePayload{}, false, fmt.Errorf("stat file before delete %s: %w", resolved, err)
	}
	trashDir := AuditTrashDir(stagingRoot, guard)
	backupPath := nextAuditSnapshotPath(trashDir, resolved, ".del")
	if guard != nil {
		var err error
		backupPath, err = guard.AssertWritablePath(backupPath)
		if err != nil {
			return FileRestorePayload{}, false, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(backupPath), 0o755); err != nil {
		return FileRestorePayload{}, false, fmt.Errorf("create trash dir %s: %w", filepath.Dir(backupPath), err)
	}
	if err := os.Rename(resolved, backupPath); err != nil {
		if !errors.Is(err, syscall.EXDEV) {
			return FileRestorePayload{}, false, fmt.Errorf("stage delete snapshot %s: %w", backupPath, err)
		}
		if err := copyFileToPath(ctx, resolved, backupPath); err != nil {
			return FileRestorePayload{}, false, fmt.Errorf("stage delete snapshot %s: %w", backupPath, err)
		}
		if err := os.Remove(resolved); err != nil && !errors.Is(err, os.ErrNotExist) {
			return FileRestorePayload{}, false, fmt.Errorf("remove %s after staging backup: %w", resolved, err)
		}
	}
	_ = tagger.SyncDir(filepath.Dir(resolved))
	return FileRestorePayload{
		TargetPath:    resolved,
		BackupPath:    backupPath,
		ExistedBefore: true,
	}, true, nil
}

func copyFileToPath(ctx context.Context, srcPath, dstPath string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("copy %s: %w", srcPath, err)
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", srcPath, err)
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dstPath), "."+filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp %s: %w", dstPath, err)
	}
	tmpPath := out.Name()
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("copy %s to %s: %w", srcPath, tmpPath, err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync %s: %w", tmpPath, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename %s to %s: %w", tmpPath, dstPath, err)
	}
	return nil
}

func verifyExpectedHash(path, expectedSHA256 string) error {
	want := strings.TrimSpace(expectedSHA256)
	if want == "" {
		return nil
	}
	actual, err := FileSHA256(path)
	if err != nil {
		return fmt.Errorf("verify file hash %s: %w", path, err)
	}
	if !strings.EqualFold(actual, want) {
		return fmt.Errorf("conflict: %s was modified after this audit entry (hash mismatch)", path)
	}
	return nil
}

func executeFileRestore(ctx context.Context, p FileRestorePayload, guard *tagger.PathGuard) error {
	target := filepath.Clean(strings.TrimSpace(p.TargetPath))
	if target == "" {
		return fmt.Errorf("file_restore payload missing target_path")
	}
	if guard != nil {
		var err error
		target, err = guard.AssertWritablePath(target)
		if err != nil {
			return err
		}
	}
	if !p.ExistedBefore {
		if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err := verifyExpectedHash(target, p.ExpectedSHA256); err != nil {
			return err
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove created file %s: %w", target, err)
		}
		_ = tagger.SyncDir(filepath.Dir(target))
		return nil
	}

	if strings.TrimSpace(p.BackupPath) == "" {
		return fmt.Errorf("file_restore payload missing backup_path for %s", target)
	}
	if p.ExpectedSHA256 != "" {
		if _, err := os.Stat(target); err == nil {
			if hErr := verifyExpectedHash(target, p.ExpectedSHA256); hErr != nil {
				return hErr
			}
		}
	} else if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("conflict: cannot restore %s because a newer file already exists there", target)
	}

	if err := copyFileAtomic(ctx, p.BackupPath, target, 0o644, guard); err != nil {
		return fmt.Errorf("restore %s from backup: %w", target, err)
	}
	return nil
}
