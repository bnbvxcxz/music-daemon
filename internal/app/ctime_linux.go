//go:build linux

package app

import (
	"os"
	"syscall"
	"time"
)

func fileCTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)).UTC()
	}
	return info.ModTime().UTC()
}
