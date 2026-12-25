package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidDirectoryConfig holds the ErrInvalidDirectoryConfig value.
var ErrInvalidDirectoryConfig = errors.New("invalid directory configuration")

func resolveCleanRoot(raw string) string {
	clean := filepath.Clean(strings.TrimSpace(raw))
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

func rootsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if rel, err := filepath.Rel(a, b); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	if rel, err := filepath.Rel(b, a); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	return false
}

// ValidateDirectoryConfig validates music, staging, and read-only library roots.
func ValidateDirectoryConfig(cfg DirectoryConfig) error {
	music := strings.TrimSpace(cfg.MusicRoot)
	staging := strings.TrimSpace(cfg.StagingRoot)
	if music == "" {
		return fmt.Errorf("%w: music_root is required", ErrInvalidDirectoryConfig)
	}
	if staging == "" {
		return fmt.Errorf("%w: staging_root is required", ErrInvalidDirectoryConfig)
	}
	musicResolved := resolveCleanRoot(music)
	stagingResolved := resolveCleanRoot(staging)
	if musicResolved == "/" || stagingResolved == "/" {
		return fmt.Errorf("%w: root directory '/' cannot be used as music_root or staging_root", ErrInvalidDirectoryConfig)
	}
	if rootsOverlap(musicResolved, stagingResolved) {
		return fmt.Errorf("%w: music_root %q and staging_root %q must not overlap", ErrInvalidDirectoryConfig, music, staging)
	}
	if rs := ProbeRootStatus(music, "rw"); !rs.Exists || !rs.Writable {
		return fmt.Errorf("%w: music_root %q is %s", ErrInvalidDirectoryConfig, music, rs.Error)
	}
	if rs := ProbeRootStatus(staging, "rw"); !rs.Exists || !rs.Writable {
		return fmt.Errorf("%w: staging_root %q is %s", ErrInvalidDirectoryConfig, staging, rs.Error)
	}
	for _, ro := range cfg.ReadOnlyRoots {
		ro = strings.TrimSpace(ro)
		if ro == "" {
			continue
		}
		roResolved := resolveCleanRoot(ro)
		if roResolved == "/" {
			return fmt.Errorf("%w: root directory '/' cannot be used as a read-only root", ErrInvalidDirectoryConfig)
		}
		if rootsOverlap(roResolved, musicResolved) || rootsOverlap(roResolved, stagingResolved) {
			return fmt.Errorf("%w: read-only root %q overlaps with writable root", ErrInvalidDirectoryConfig, ro)
		}
		if rs := ProbeRootStatus(ro, "ro"); !rs.Exists {
			return fmt.Errorf("%w: read-only root %q is %s", ErrInvalidDirectoryConfig, ro, rs.Error)
		}
		if _, err := os.ReadDir(ro); err != nil {
			return fmt.Errorf("%w: read-only root %q is not readable: %w", ErrInvalidDirectoryConfig, ro, err)
		}
	}
	return nil
}
