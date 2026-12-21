// Package tagger enforces writable-library path guards, atomic cross-device
// file moves, and MusicBrainz-keyed audio tag planning and writing.
package tagger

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
	"sync"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

var (
	// ErrReadOnlyPath is returned when an operation attempts to mutate a file inside a read-only root such as /vg-ost.
	ErrReadOnlyPath = errors.New("path is inside a read-only library root")
	// ErrOutsideWritableRoot is returned when a mutation targets a path outside configured writable roots.
	ErrOutsideWritableRoot = errors.New("path is outside configured writable library roots")
	// ErrInvalidPath is returned when an empty or relative path cannot be safely resolved.
	ErrInvalidPath = errors.New("invalid library path")
)

// PathGuard enforces read-only root isolation (resolving symlinks via EvalSymlinks)
// before any tag write, move, sidecar write, or deletion occurs.
type PathGuard struct {
	mu            sync.RWMutex
	WritableRoots []string
	ReadOnlyRoots []string
}

// Roots safely returns copies of WritableRoots and ReadOnlyRoots.
func (g *PathGuard) Roots() (writableRoots, readOnlyRoots []string) {
	if g == nil {
		return nil, nil
	}
	g.mu.RLock()
	writableRoots = append([]string(nil), g.WritableRoots...)
	readOnlyRoots = append([]string(nil), g.ReadOnlyRoots...)
	g.mu.RUnlock()
	return writableRoots, readOnlyRoots
}

// SetRoots safely updates WritableRoots and ReadOnlyRoots at runtime.
func (g *PathGuard) SetRoots(writableRoots, readOnlyRoots []string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.WritableRoots = append([]string(nil), writableRoots...)
	g.ReadOnlyRoots = append([]string(nil), readOnlyRoots...)
	g.mu.Unlock()
}

// NewPathGuard constructs a PathGuard with the given writable and read-only library roots.
func NewPathGuard(writableRoots, readOnlyRoots []string) *PathGuard {
	return &PathGuard{
		WritableRoots: append([]string(nil), writableRoots...),
		ReadOnlyRoots: append([]string(nil), readOnlyRoots...),
	}
}

// IsReadOnlyPath reports whether target (or its symlink target) resides inside any ReadOnlyRoot.
func (g *PathGuard) IsReadOnlyPath(target string) (bool, error) {
	if g == nil {
		return false, nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	resolved, err := resolvePathWithSymlinks(target)
	if err != nil {
		return false, err
	}
	return g.isReadOnlyPathLocked(resolved)
}

func (g *PathGuard) isReadOnlyPathLocked(resolved string) (bool, error) {
	for _, root := range g.ReadOnlyRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		resolvedRoot, err := resolvePathWithSymlinks(root)
		if err != nil {
			return false, fmt.Errorf("resolve read-only root %q: %w", root, err)
		}
		if isPathWithin(resolved, resolvedRoot) {
			return true, nil
		}
	}
	return false, nil
}

// AssertWritablePath verifies that target resolves outside all ReadOnlyRoots (following symlinks)
// and, when WritableRoots are configured, inside at least one WritableRoot.
func (g *PathGuard) AssertWritablePath(target string) (string, error) {
	if g == nil {
		return resolvePathWithSymlinks(target)
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	resolved, err := resolvePathWithSymlinks(target)
	if err != nil {
		return "", err
	}

	ro, err := g.isReadOnlyPathLocked(resolved)
	if err != nil {
		return "", err
	}
	if ro {
		return "", fmt.Errorf("%w: %s", ErrReadOnlyPath, target)
	}

	if len(g.WritableRoots) > 0 {
		inside := false
		for _, root := range g.WritableRoots {
			if strings.TrimSpace(root) == "" {
				continue
			}
			resolvedRoot, err := resolvePathWithSymlinks(root)
			if err != nil {
				return "", fmt.Errorf("resolve writable root %q: %w", root, err)
			}
			if isPathWithin(resolved, resolvedRoot) {
				inside = true
				break
			}
		}
		if !inside {
			return "", fmt.Errorf("%w: %s", ErrOutsideWritableRoot, target)
		}
	}

	return resolved, nil
}

// AssertReadablePath verifies that target resolves inside at least one configured
// WritableRoot or ReadOnlyRoot (following symlinks). When no roots are configured,
// it resolves and returns the cleaned target path.
func (g *PathGuard) AssertReadablePath(target string) (string, error) {
	if g == nil {
		return resolvePathWithSymlinks(target)
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	resolved, err := resolvePathWithSymlinks(target)
	if err != nil {
		return "", err
	}
	ro, err := g.isReadOnlyPathLocked(resolved)
	if err != nil {
		return "", err
	}
	if ro {
		return resolved, nil
	}
	hasWritable := false
	for _, root := range g.WritableRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		hasWritable = true
		resolvedRoot, rErr := resolvePathWithSymlinks(root)
		if rErr != nil {
			return "", fmt.Errorf("resolve writable root %q: %w", root, rErr)
		}
		if isPathWithin(resolved, resolvedRoot) {
			return resolved, nil
		}
	}
	hasReadOnly := false
	for _, root := range g.ReadOnlyRoots {
		if strings.TrimSpace(root) != "" {
			hasReadOnly = true
			break
		}
	}
	if !hasWritable && !hasReadOnly {
		return resolved, nil
	}
	return "", fmt.Errorf("%w: %s", ErrOutsideWritableRoot, target)
}

// resolvePathWithSymlinks resolves symlinks for existing paths, or for the deepest
// existing ancestor (including dangling symlinks) when the leaf or parent dirs do not exist.
func resolvePathWithSymlinks(target string) (string, error) {
	return resolvePathWithSymlinksDepth(target, 0)
}

func resolvePathWithSymlinksDepth(target string, depth int) (string, error) {
	const maxSymlinkDepth = 40
	if depth > maxSymlinkDepth {
		return "", fmt.Errorf("%w: too many levels of symbolic links", ErrInvalidPath)
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return "", ErrInvalidPath
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidPath, err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}

	// Walk upward until an existing ancestor (or dangling symlink) is found.
	var suffix []string
	cur := abs
	for {
		if info, lErr := os.Lstat(cur); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
			linkTarget, rErr := os.Readlink(cur)
			if rErr == nil {
				if !filepath.IsAbs(linkTarget) {
					linkTarget = filepath.Join(filepath.Dir(cur), linkTarget)
				}
				parts := make([]string, 0, 1+len(suffix))
				parts = append(parts, linkTarget)
				for i := len(suffix) - 1; i >= 0; i-- {
					parts = append(parts, suffix[i])
				}
				return resolvePathWithSymlinksDepth(filepath.Join(parts...), depth+1)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, 1+len(suffix))
			parts = append(parts, resolved)
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

func isPathWithin(candidate, root string) bool {
	c := filepath.Clean(candidate)
	r := filepath.Clean(root)
	if c == r {
		return true
	}
	if r == string(filepath.Separator) {
		return strings.HasPrefix(c, r)
	}
	return strings.HasPrefix(c, r+string(filepath.Separator))
}

// renameFunc is an injectable hook so tests can deterministically exercise EXDEV fallback.
var renameFunc = os.Rename

// MoveFile moves src to dst while enforcing guard on both endpoints and refusing
// to overwrite an existing destination file.
func MoveFile(ctx context.Context, src, dst string, guard *PathGuard) error {
	return moveFile(ctx, src, dst, guard, false)
}

// MoveFileOverwrite moves src to dst while enforcing guard on both endpoints,
// allowing replacement of an existing destination file for explicit upgrade/replace flows.
func MoveFileOverwrite(ctx context.Context, src, dst string, guard *PathGuard) error {
	return moveFile(ctx, src, dst, guard, true)
}

func moveFile(ctx context.Context, src, dst string, guard *PathGuard, overwrite bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resolvedSrc, err := guard.AssertWritablePath(src)
	if err != nil {
		return err
	}
	resolvedDst, err := guard.AssertWritablePath(dst)
	if err != nil {
		return err
	}
	if resolvedSrc == resolvedDst {
		return nil
	}
	if norm.NFKC.String(strings.ToLower(resolvedSrc)) == norm.NFKC.String(strings.ToLower(resolvedDst)) {
		return TwoStepRename(ctx, resolvedSrc, resolvedDst, guard)
	}
	if !overwrite {
		if _, err := os.Lstat(resolvedDst); err == nil {
			return fmt.Errorf("destination already exists %s: %w", resolvedDst, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat destination %s: %w", resolvedDst, err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(resolvedDst), 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}

	if err := renameFunc(resolvedSrc, resolvedDst); err == nil {
		return nil
	} else if !isCrossDeviceErr(err) {
		return fmt.Errorf("rename %s to %s: %w", resolvedSrc, resolvedDst, err)
	}

	return copySyncRenameAndRemove(ctx, resolvedSrc, resolvedDst)
}

func isCrossDeviceErr(err error) bool {
	return errors.Is(err, syscall.EXDEV)
}

func copySyncRenameAndRemove(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source %s: %w", src, err)
	}
	defer in.Close()

	srcInfo, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat source %s: %w", src, err)
	}

	dstDir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dstDir, ".music-daemon-move-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dstDir, err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := copyWithContext(ctx, tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copy %s to temp: %w", src, err)
	}
	if err := tmp.Chmod(srcInfo.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp %s: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync temp %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp %s: %w", tmpPath, err)
	}

	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("atomic rename %s to %s: %w", tmpPath, dst, err)
	}
	cleanupTmp = false

	_ = SyncDir(dstDir)

	if err := os.Remove(src); err != nil {
		return fmt.Errorf("remove source %s after copy: %w", src, err)
	}
	return nil
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return fmt.Errorf("write destination file: %w", writeErr)
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("read source file: %w", readErr)
		}
	}
}

// CleanupEmptyDirs removes empty directories walking upward from dir until stopAt (exclusive).
func CleanupEmptyDirs(dir, stopAt string, guard *PathGuard) error {
	resolvedDir, err := resolvePathWithSymlinks(dir)
	if err != nil {
		return err
	}
	resolvedStop, err := resolvePathWithSymlinks(stopAt)
	if err != nil {
		return err
	}

	cur := resolvedDir
	for isPathWithin(cur, resolvedStop) && cur != resolvedStop {
		if _, err := guard.AssertWritablePath(cur); err != nil {
			return err
		}
		entries, err := os.ReadDir(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				cur = filepath.Dir(cur)
				continue
			}
			return fmt.Errorf("read dir %s: %w", cur, err)
		}
		if len(entries) > 0 {
			break
		}
		if err := os.Remove(cur); err != nil {
			return fmt.Errorf("remove empty dir %s: %w", cur, err)
		}
		cur = filepath.Dir(cur)
	}
	return nil
}

const (
	maxPathComponentBytes      = 255
	maxSidecarTempReserveBytes = 7
)

// BuildTrackPath formats the canonical library destination path for a track:
// <root>/<AlbumArtist>/<Album>/<TrackNum> - <Title><ext> (or <Disc>-<TrackNum> for multi-disc).
func BuildTrackPath(root, albumArtist, album string, discNum, trackNum int, title, ext string, multiDisc bool) string {
	artistDir := SanitizePathComponent(albumArtist)
	if artistDir == "" {
		artistDir = "Unknown Artist"
	}
	albumDir := SanitizePathComponent(album)
	if albumDir == "" {
		albumDir = "Unknown Album"
	}
	trackTitle := SanitizePathComponent(title)
	if trackTitle == "" {
		trackTitle = "Unknown Track"
	}

	var prefix string
	if multiDisc && discNum > 0 {
		prefix = fmt.Sprintf("%d-%02d", discNum, max(0, trackNum))
	} else {
		prefix = fmt.Sprintf("%02d", max(0, trackNum))
	}

	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	reserve := max(len(cleanExt), 5) + maxSidecarTempReserveBytes
	filename := truncateUTF8Bytes(fmt.Sprintf("%s - %s", prefix, trackTitle), maxPathComponentBytes-reserve) + cleanExt
	return filepath.Join(root, artistDir, albumDir, filename)
}

// SanitizePathComponent normalizes to NFC, strips invisible Unicode bidi/control
// marks, replaces filesystem-unsafe characters, and enforces <= 255 UTF-8 bytes.
func SanitizePathComponent(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	nfc := norm.NFC.String(trimmed)
	var b strings.Builder
	b.Grow(len(nfc))
	for _, r := range nfc {
		if isInvisibleOrControl(r) {
			continue
		}
		switch r {
		case '/', '\\', ':', '*', '?', '<', '>', '|':
			b.WriteByte('_')
		case '"':
			b.WriteByte('\'')
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	cleaned = strings.Trim(cleaned, ".")
	cleaned = strings.TrimSpace(cleaned)
	return truncateUTF8Bytes(cleaned, maxPathComponentBytes)
}

func isInvisibleOrControl(r rune) bool {
	if unicode.IsControl(r) {
		return true
	}
	// Strip zero-width, BOM, and Unicode bidirectional control characters.
	return (r >= 0x200B && r <= 0x200F) ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2060 && r <= 0x206F) ||
		r == 0xFEFF
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "-" + hex.EncodeToString(sum[:4])
	if maxBytes <= len(suffix) {
		return truncateUTF8BytesPlain(s, maxBytes)
	}
	prefix := truncateUTF8BytesPlain(s, maxBytes-len(suffix))
	if prefix == "" {
		return strings.TrimPrefix(suffix, "-")
	}
	return prefix + suffix
}

func truncateUTF8BytesPlain(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for i, r := range s {
		w := utf8.RuneLen(r)
		if i+w > maxBytes {
			break
		}
		end = i + w
	}
	return strings.TrimSpace(s[:end])
}
