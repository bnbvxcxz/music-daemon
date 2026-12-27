package tagger

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	tempWritePrefix  = ".__mdtmp_wr_"
	tempMovePrefix   = ".__mdtmp_mv_"
	tempIntentSuffix = ".intent"
	defaultOrphanAge = 10 * time.Minute
)

var tempIDSeq atomic.Uint64

func nextTempID() string {
	n := tempIDSeq.Add(1)
	return fmt.Sprintf("%d_%d_%d", time.Now().UnixNano(), os.Getpid(), n)
}

// CreateTempFile creates a temporary file in dir with a non-audio .tmp suffix
// so library scanners ignore in-flight writes.
func CreateTempFile(dir, prefix string) (*os.File, error) {
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = ".md-tmp-"
	}
	f, err := os.CreateTemp(dir, p+"*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	return f, nil
}

// SyncDir flushes directory metadata updates to disk. Filesystems that do not
// support directory fsync (such as some SMB/FUSE/NTFS/tmpfs mounts) return
// EINVAL/ENOTSUP/EOPNOTSUPP/EBADF/EROFS and are tolerated gracefully.
func SyncDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		if isIgnorableSyncErr(err) || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open dir for sync %s: %w", dir, err)
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil && !isIgnorableSyncErr(syncErr) {
		return fmt.Errorf("sync dir %s: %w", dir, syncErr)
	}
	if closeErr != nil && !isIgnorableSyncErr(closeErr) {
		return fmt.Errorf("close synced dir %s: %w", dir, closeErr)
	}
	return nil
}

func isIgnorableSyncErr(err error) bool {
	return errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.EBADF) ||
		errors.Is(err, syscall.EROFS)
}

func syncFileHandle(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if isIgnorableSyncErr(err) {
			return nil
		}
		return fmt.Errorf("open file for sync %s: %w", path, err)
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil && !isIgnorableSyncErr(syncErr) {
		return fmt.Errorf("sync file %s: %w", path, syncErr)
	}
	if closeErr != nil && !isIgnorableSyncErr(closeErr) {
		return fmt.Errorf("close synced file %s: %w", path, closeErr)
	}
	return nil
}

// AtomicWriteFile writes data to a sibling temp file, fsyncs the file, closes
// it, atomically renames it onto path, and fsyncs the parent directory.
// When guard is non-nil, path must resolve inside a writable root.
func AtomicWriteFile(ctx context.Context, path string, data []byte, perm os.FileMode, guard *PathGuard) error {
	_, err := atomicWriteFile(ctx, path, data, perm, guard, true)
	return err
}

// AtomicWriteFileExclusive behaves like AtomicWriteFile but leaves an existing
// file untouched and returns wrote=false, err=nil if path already exists.
func AtomicWriteFileExclusive(ctx context.Context, path string, data []byte, perm os.FileMode, guard *PathGuard) (bool, error) {
	return atomicWriteFile(ctx, path, data, perm, guard, false)
}

func atomicWriteFile(ctx context.Context, path string, data []byte, perm os.FileMode, guard *PathGuard, overwrite bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	target := filepath.Clean(strings.TrimSpace(path))
	if guard != nil {
		resolved, err := guard.AssertWritablePath(target)
		if err != nil {
			return false, err
		}
		target = resolved
	} else if target == "" || !filepath.IsAbs(target) {
		return false, ErrInvalidPath
	}

	if !overwrite {
		if _, err := os.Lstat(target); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("stat target %s: %w", target, err)
		}
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("create parent dir %s: %w", dir, err)
	}

	tmpPath := filepath.Join(dir, tempWritePrefix+nextTempID())
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return false, fmt.Errorf("create temp file %s: %w", tmpPath, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("write temp file %s: %w", tmpPath, err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("chmod temp file %s: %w", tmpPath, err)
	}
	if err := f.Sync(); err != nil && !isIgnorableSyncErr(err) {
		_ = f.Close()
		return false, fmt.Errorf("sync temp file %s: %w", tmpPath, err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close temp file %s: %w", tmpPath, err)
	}

	if !overwrite {
		if err := os.Link(tmpPath, target); err == nil {
			_ = os.Remove(tmpPath)
			cleanup = false
			if err := SyncDir(dir); err != nil {
				return true, err
			}
			return true, nil
		} else if errors.Is(err, os.ErrExist) {
			return false, nil
		} else if _, statErr := os.Lstat(target); statErr == nil {
			return false, nil
		}
		// Fallback for filesystems that do not support hard links (vfat/some FUSE/SMB).
	}

	if err := renameFunc(tmpPath, target); err != nil {
		return false, fmt.Errorf("rename temp file %s to %s: %w", tmpPath, target, err)
	}
	cleanup = false
	if err := SyncDir(dir); err != nil {
		return true, err
	}
	return true, nil
}

// AtomicReplaceFile fsyncs an already-written sibling tmpPath, atomically renames
// it onto dstPath, and fsyncs the destination directory.
func AtomicReplaceFile(tmpPath, dstPath string, guard *PathGuard) error {
	target := filepath.Clean(strings.TrimSpace(dstPath))
	if guard != nil {
		resolved, err := guard.AssertWritablePath(target)
		if err != nil {
			return err
		}
		target = resolved
	}
	if err := syncFileHandle(tmpPath); err != nil {
		return err
	}
	if err := renameFunc(tmpPath, target); err != nil {
		return fmt.Errorf("replace file %s: %w", target, err)
	}
	return SyncDir(filepath.Dir(target))
}

// TwoStepRename performs a crash-recoverable two-step rename (`src -> .__mdtmp_mv_<id> -> dst`)
// suitable for case-only renames on case-insensitive mounts as well as cross-directory moves.
// An adjacent `.intent` sidecar records the intended destination so startup/scan recovery can
// reconcile an interrupted rename safely.
func TwoStepRename(ctx context.Context, src, dst string, guard *PathGuard) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resolvedSrc := filepath.Clean(strings.TrimSpace(src))
	resolvedDst := filepath.Clean(strings.TrimSpace(dst))
	if guard != nil {
		var err error
		if resolvedSrc, err = guard.AssertWritablePath(resolvedSrc); err != nil {
			return err
		}
		if resolvedDst, err = guard.AssertWritablePath(resolvedDst); err != nil {
			return err
		}
	}
	if resolvedSrc == "" || resolvedDst == "" || resolvedSrc == resolvedDst {
		return nil
	}

	srcDir := filepath.Dir(resolvedSrc)
	dstDir := filepath.Dir(resolvedDst)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory %s: %w", dstDir, err)
	}

	tmpName := tempMovePrefix + nextTempID()
	tmpPath := filepath.Join(srcDir, tmpName)
	intentPath := tmpPath + tempIntentSuffix

	if err := AtomicWriteFile(ctx, intentPath, []byte(resolvedDst+"\n"), 0o644, nil); err != nil {
		return fmt.Errorf("write move intent: %w", err)
	}
	cleanupIntent := true
	defer func() {
		if cleanupIntent {
			_ = os.Remove(intentPath)
		}
	}()

	if err := renameFunc(resolvedSrc, tmpPath); err != nil {
		return fmt.Errorf("stage two-step rename %s: %w", resolvedSrc, err)
	}
	_ = SyncDir(srcDir)

	if err := renameFunc(tmpPath, resolvedDst); err != nil {
		if info, sErr := os.Lstat(tmpPath); sErr == nil && !info.IsDir() && isCrossDeviceErr(err) {
			if cErr := copySyncRenameAndRemove(ctx, tmpPath, resolvedDst); cErr != nil {
				_ = renameFunc(tmpPath, resolvedSrc)
				return cErr
			}
		} else {
			// Roll back step 1 cleanly so source is preserved on failure.
			_ = renameFunc(tmpPath, resolvedSrc)
			_ = SyncDir(srcDir)
			return fmt.Errorf("complete two-step rename to %s: %w", resolvedDst, err)
		}
	}
	_ = SyncDir(dstDir)
	_ = os.Remove(intentPath)
	cleanupIntent = false
	_ = SyncDir(srcDir)
	return nil
}

// CleanupOrphanedTempFiles reconciles interrupted two-step moves using `.intent`
// files when present, and prunes orphaned write/probe/staging temp files older
// than maxAge under root. Directories without a known move-intent file are never
// deleted.
func CleanupOrphanedTempFiles(ctx context.Context, root string, maxAge time.Duration, guard *PathGuard) (int, error) {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return 0, nil
	}
	if maxAge <= 0 {
		maxAge = defaultOrphanAge
	}
	if guard != nil {
		resolved, err := guard.AssertWritablePath(trimmed)
		if err != nil {
			if errors.Is(err, ErrReadOnlyPath) {
				return 0, nil
			}
			return 0, err
		}
		trimmed = resolved
	}
	cutoff := time.Now().Add(-maxAge)
	cleaned := 0

	err := filepath.WalkDir(trimmed, func(p string, d fs.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if walkErr == nil && d != nil {
			if d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			if !d.IsDir() {
				cleaned += handleOrphanWalkFile(ctx, p, trimmed, cutoff, d, guard)
			}
		}
		return nil
	})
	if err != nil {
		return cleaned, fmt.Errorf("cleanup orphaned temps under %s: %w", trimmed, err)
	}
	return cleaned, nil
}

func handleOrphanWalkFile(ctx context.Context, p, root string, cutoff time.Time, d fs.DirEntry, guard *PathGuard) int {
	name := d.Name()
	if strings.HasPrefix(name, tempMovePrefix) && strings.HasSuffix(name, tempIntentSuffix) {
		if reconcileMoveIntent(ctx, p, root, guard) {
			return 1
		}
		return 0
	}
	if !isDisposableOrphanTempName(name) {
		return 0
	}
	info, err := d.Info()
	if err == nil && !info.ModTime().After(cutoff) {
		if os.Remove(p) == nil {
			return 1
		}
	}
	return 0
}

func reconcileMoveIntent(ctx context.Context, intentPath, root string, guard *PathGuard) bool {
	stagePath := strings.TrimSuffix(intentPath, tempIntentSuffix)
	raw, err := os.ReadFile(intentPath)
	if err != nil {
		return false
	}
	target := filepath.Clean(strings.TrimSpace(string(raw)))
	if target == "" {
		return false
	}
	if guard != nil {
		resolved, gErr := guard.AssertWritablePath(target)
		if gErr != nil {
			return false
		}
		target = resolved
	} else {
		resolvedTarget := resolvePathSymlinkParent(target)
		resolvedRoot := resolvePathSymlinkParent(root)
		if !isPathWithin(resolvedTarget, resolvedRoot) {
			return false
		}
		target = resolvedTarget
	}
	if _, err := os.Lstat(stagePath); errors.Is(err, os.ErrNotExist) {
		// Move already completed before crash removed the intent file.
		_ = os.Remove(intentPath)
		return true
	}
	if _, err := os.Lstat(target); err == nil {
		// Target already exists; do not clobber either copy automatically.
		return false
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false
	}
	if err := renameFunc(stagePath, target); err != nil {
		if info, sErr := os.Lstat(stagePath); sErr == nil && !info.IsDir() && isCrossDeviceErr(err) {
			if cErr := copySyncRenameAndRemove(ctx, stagePath, target); cErr != nil {
				return false
			}
		} else {
			return false
		}
	}
	_ = SyncDir(filepath.Dir(target))
	_ = os.Remove(intentPath)
	_ = SyncDir(filepath.Dir(intentPath))
	return true
}

func resolvePathSymlinkParent(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	dir := filepath.Dir(clean)
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(filepath.Clean(resolvedDir), filepath.Base(clean))
	}
	return clean
}

func isDisposableOrphanTempName(name string) bool {
	return strings.HasPrefix(name, tempWritePrefix) ||
		strings.HasPrefix(name, ".music-daemon-") ||
		strings.HasPrefix(name, ".md-perm-") ||
		strings.HasPrefix(name, ".md-tmp-") ||
		strings.HasPrefix(name, ".quarantine-copy-") ||
		strings.HasPrefix(name, ".upload-") ||
		strings.Contains(name, ".ffmpeg-tag-") ||
		strings.Contains(name, ".ffmpeg-cover-") ||
		strings.Contains(name, ".ffmpeg-hygiene-") ||
		strings.Contains(name, ".ffmpeg-transcode-")
}
