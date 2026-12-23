package tagger

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
)

// DefaultMinFreeDiskBytes is the default minimum free disk space floor (2 GiB)
// enforced before starting acquisition downloads, transcodes, or staging copies.
const DefaultMinFreeDiskBytes uint64 = 2 << 30

// ErrInsufficientDiskSpace is returned when a target root has less free space
// than the configured minimum threshold.
var ErrInsufficientDiskSpace = errors.New("insufficient free disk space")

// StatFreeSpace returns available and total bytes on the filesystem containing dir.
func StatFreeSpace(dir string) (availBytes, totalBytes uint64, err error) {
	if strings.TrimSpace(dir) == "" {
		return 0, 0, fmt.Errorf("empty directory path")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	bsize := uint64(st.Bsize)
	return st.Bavail * bsize, st.Blocks * bsize, nil
}

// CheckMinFreeSpace verifies that dir's filesystem has at least minBytes free.
// When dir does not exist or cannot be stat'd, it returns nil so callers handle
// missing-directory validation separately.
func CheckMinFreeSpace(dir string, minBytes uint64) error {
	if strings.TrimSpace(dir) == "" || minBytes == 0 {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err == nil {
		avail := st.Bavail * uint64(st.Bsize)
		if avail < minBytes {
			return fmt.Errorf("%w in %s (%d MiB free, need %d MiB)", ErrInsufficientDiskSpace, dir, avail>>20, minBytes>>20)
		}
	}
	return nil
}
