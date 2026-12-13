package app

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrInvalidDirectoryConfig holds the ErrInvalidDirectoryConfig value.
var ErrInvalidDirectoryConfig = errors.New("invalid directory configuration")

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
		if rs := ProbeRootStatus(ro, "ro"); !rs.Exists {
			return fmt.Errorf("%w: read-only root %q is %s", ErrInvalidDirectoryConfig, ro, rs.Error)
		}
		if _, err := os.ReadDir(ro); err != nil {
			return fmt.Errorf("%w: read-only root %q is not readable: %w", ErrInvalidDirectoryConfig, ro, err)
		}
	}
	return nil
}
