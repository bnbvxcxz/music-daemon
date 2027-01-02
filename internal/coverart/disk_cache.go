package coverart

import (
	"os"
	"path/filepath"
	"strings"
)

// DiskCacheDir returns the shared disk cover cache directory beneath stagingRoot.
func DiskCacheDir(stagingRoot string) string {
	root := strings.TrimSpace(stagingRoot)
	if root == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(root), ".cover-cache")
}

// CoverCacheExt normalizes an image extension or Content-Type to .jpg, .png, or .webp.
func CoverCacheExt(extOrCT string) string {
	lower := strings.ToLower(extOrCT)
	switch {
	case strings.Contains(lower, "png"):
		return ".png"
	case strings.Contains(lower, "webp"):
		return ".webp"
	default:
		return ".jpg"
	}
}

// ReadDiskCachedCover looks up stem.{jpg,png,webp} inside cacheDir and returns its path and extension.
func ReadDiskCachedCover(cacheDir, stem string) (string, string) {
	if cacheDir == "" || stem == "" {
		return "", ""
	}
	for _, ext := range []string{".jpg", ".png", ".webp"} {
		cand := filepath.Join(cacheDir, stem+ext)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			return cand, ext
		}
	}
	return "", ""
}
