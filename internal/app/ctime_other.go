//go:build !linux

package app

import (
	"os"
	"time"
)

func fileCTime(info os.FileInfo) time.Time {
	return info.ModTime().UTC()
}
